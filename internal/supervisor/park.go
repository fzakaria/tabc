package supervisor

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/fzakaria/tabc/internal/snapshot"
)

// Moving a container to another tab. The container's guest is a machine
// in one page's memory, and a page cannot be handed from one browser to
// another. What can be handed over is the machine: `tabc park` has the
// page save the guest (the unkernel SDK's snapshot) and give the bytes
// to the supervisor, and the guest stops there. The container is then
// parked: a snapshot in its state directory and no page. The next page
// to open the container's address is told to restore the snapshot in
// place of booting, and the program carries on from where the snapshot
// was taken, in the same process and with what it had in memory.
//
// The supervisor is the same one throughout, so what the supervisor
// holds stays: the program's output and input, published ports, names on
// tabc networks. What only the old page held is gone: the guest's open
// TCP connections and the second programs `tabc exec` started.
//
// `tabc park <id> FILE` saves the guest to a file instead
// (internal/snapshot), and the container runs on, or with --stop ends.
// `tabc restore FILE` starts a new container parked on that file: its
// first page resumes the guest in place of booting one.

// The messages that park and resume a guest, by their `t` field.
const (
	// toPagePark asks the page to save the guest and stop it.
	toPagePark = "park"
	// fromPageParked says the snapshot is stored and the guest stopped,
	// and fromPageParkFailed that the guest could not be saved and runs
	// on.
	fromPageParked     = "parked"
	fromPageParkFailed = "parkfailed"
	// fromPageResumed says the page restored the snapshot and the
	// program runs again.
	fromPageResumed = "resumed"
)

// snapshotFile is the parked guest in the container's state directory,
// and snapshotMode its mode: a snapshot is the program's memory, with
// whatever secrets the program holds.
const (
	snapshotFile = "snapshot.bin"
	snapshotMode = 0o600
)

// A container parked between pages keeps its guest on disk, in a
// directory of the user's cache, and not in the container's state
// directory: state is in memory on Linux, and a guest is tens or
// hundreds of megabytes.
const (
	parkedCacheName = "tabc"
	parkedDirName   = "parked"
	parkedDirMode   = 0o700
	parkedSuffix    = ".bin"
)

// A page may compress the snapshot before storing it, and says so in
// the request's content encoding. The supervisor keeps the bytes as
// they came and serves them under the same encoding, so the next page's
// browser undoes the compression. gzip is the one encoding every
// browser both makes and undoes.
const (
	headerContentEncoding = "Content-Encoding"
	encodingGzip          = "gzip"
)

// temporarySuffix names the file a snapshot is written to before it
// takes the snapshot's own name.
const temporarySuffix = ".tmp"

// snapshotSlackBytes is how much larger than the guest's memory a
// snapshot may be: the SDK's header and a few bytes for each chunk of
// memory.
const snapshotSlackBytes = 16 << 20

// parkTimeout is how long a page has to save the guest and store the
// snapshot. The snapshot is tens of megabytes, and the page may be at
// the far end of a slow connection.
const parkTimeout = 2 * time.Minute

// requestPark is the control request `tabc park` sends. Its connection
// stays open until the page has answered, which is longer than other
// requests are given.
const requestPark = "park"

// phase is where the supervisor's conversation with a page stands.
type phase int

const (
	// phaseLive: the page that is connected, or the first page still to
	// connect, is the container.
	phaseLive phase = iota
	// phaseParking: the page was asked to save the guest and has not
	// answered.
	phaseParking
	// phaseParked: the guest is a snapshot the supervisor holds, and no
	// page is the container.
	phaseParked
	// phaseResuming: a page was told to restore the snapshot and has not
	// answered.
	phaseResuming
)

// Stats are the times and sizes a page reports for a park or a resume,
// by name: milliseconds and bytes.
type Stats map[string]float64

// String returns the numbers as the log shows them: name=value, in the
// order of the names.
func (stats Stats) String() string {
	names := make([]string, 0, len(stats))
	for name := range stats {
		names = append(names, name)
	}
	sort.Strings(names)

	parts := make([]string, 0, len(names))
	for _, name := range names {
		parts = append(parts, fmt.Sprintf("%s=%.0f", name, stats[name]))
	}
	return strings.Join(parts, " ")
}

// parkOutcome is a page's answer to being asked to park.
type parkOutcome struct {
	stats Stats
	err   error
}

// The reasons a park is refused before the page is asked.
var (
	errParked        = errors.New("the container is parked: it has no page, and resumes in the next browser to open its address")
	errNoPageYet     = errors.New("the container has no page yet")
	errParkBusy      = errors.New("the container is already being parked or resumed")
	errParkTimeout   = errors.New("the page did not park the guest in time")
	errPageLeft      = errors.New("the page went away while parking, and the container with it")
	errNotRunning    = errors.New("the container is not running")
	errSnapshotState = errors.New("no snapshot is wanted now")
	errHeadlessMove  = errors.New("the container runs in tabc's own browser, whose page no other browser can open: give a file to save the guest to (tabc park <id> FILE)")
	errStopNeedsFile = errors.New("--stop needs a file to save the guest to")
)

// parkKind is what becomes of the guest once the page has saved it.
type parkKind int

const (
	// parkStops: the guest stops in the page, which is let go. The
	// container is parked, or ended if that was asked for.
	parkStops parkKind = iota
	// parkRunsOn: the guest runs on in the same page.
	parkRunsOn
)

// setPhase moves the conversation to a phase and wakes whoever waits
// for one. The caller holds s.mu.
func (s *session) setPhase(next phase) {
	s.phase = next
	s.changed.Broadcast()
}

// inPhase reports whether the conversation is in a phase.
func (s *session) inPhase(want phase) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.phase == want
}

// park asks the page to save the guest and waits for the page's answer:
// the page's numbers once the snapshot is stored and the guest stopped,
// or why the guest was not saved.
func (s *session) park(timeout time.Duration, kind parkKind) (Stats, error) {
	// One park at a time, and only of a guest some page is running.
	s.mu.Lock()
	refusal := s.parkRefusal()
	if refusal != nil {
		s.mu.Unlock()
		return nil, refusal
	}
	answer := make(chan parkOutcome, 1)
	s.parkAnswer = answer
	s.parkKind = kind
	s.setPhase(phaseParking)
	s.mu.Unlock()

	if err := s.send(pageMessage{Type: toPagePark, Keep: kind == parkRunsOn}); err != nil {
		s.endPark(parkOutcome{err: err})
	}

	select {
	case outcome := <-answer:
		return outcome.stats, outcome.err
	case <-time.After(timeout):
		// The page may still answer. A late "parked" is honoured, since
		// the guest has stopped by then; the caller is only told that
		// nothing is known yet.
		return nil, errParkTimeout
	}
}

// parkRefusal returns why the guest cannot be parked now, or nil when a
// page is running it. The caller holds s.mu.
func (s *session) parkRefusal() error {
	switch {
	case s.phase == phaseParked:
		return errParked
	case s.phase != phaseLive:
		return errParkBusy
	case s.socket == nil:
		return errNoPageYet
	}
	return nil
}

// endPark answers the park in progress, if there is one. A park that
// failed makes the page the container again, and the page takes the
// signals that were held while the park was tried.
func (s *session) endPark(outcome parkOutcome) {
	s.mu.Lock()
	var held []string
	if s.phase == phaseParking && outcome.err != nil {
		s.setPhase(phaseLive)
		held, s.heldSignals = s.heldSignals, nil
	}
	if s.parkAnswer != nil {
		s.parkAnswer <- outcome
		s.parkAnswer = nil
	}
	s.mu.Unlock()

	s.sendSignals(held)
}

// sendSignals sends the page signals that were held for one.
func (s *session) sendSignals(held []string) {
	for _, name := range held {
		if err := s.send(pageMessage{Type: toPageKill, Signal: name}); err != nil {
			s.logf("kill %s, held for a page: %v", name, err)
		}
	}
}

// parked records that the page on socket stored the snapshot. A guest
// that was to run on does, in the same page, which takes the signals
// held meanwhile. A guest that stopped has its page let go: the next
// page to connect is told to restore. It reports whether the page is
// let go.
func (s *session) parked(socket *websocket.Conn, stats Stats) bool {
	s.mu.Lock()
	if s.phase != phaseParking || s.socket != socket {
		s.mu.Unlock()
		return false
	}
	if s.parkKind == parkRunsOn {
		held := s.heldSignals
		s.heldSignals = nil
		answer := s.parkAnswer
		s.parkAnswer = nil
		s.setPhase(phaseLive)
		s.mu.Unlock()

		s.logf("saved, and running on: %s", stats)
		if answer != nil {
			answer <- parkOutcome{stats: stats}
		}
		s.sendSignals(held)
		return false
	}
	s.socket = nil
	s.setPhase(phaseParked)
	s.mu.Unlock()

	s.logf("parked: %s", stats)
	s.endPark(parkOutcome{stats: stats})
	return true
}

// resumed records that the page restored the snapshot: the page is the
// container, and takes the signals that were held for one.
func (s *session) resumed(stats Stats) {
	s.mu.Lock()
	if s.phase != phaseResuming {
		s.mu.Unlock()
		return
	}
	held := s.heldSignals
	s.heldSignals = nil
	s.setPhase(phaseLive)
	s.mu.Unlock()

	s.logf("resumed: %s", stats)
	// A container started on a snapshot (`tabc restore`) has no page
	// that booted: the guest is up once the first page has resumed it.
	s.markUp()
	if s.onResumed != nil {
		s.onResumed()
	}
	s.sendSignals(held)
}

// resumeFailed handles an error from the page on socket. A page that
// was restoring the snapshot and could not is let go, and the container
// stays parked for the next page: the snapshot is as good as it was. It
// reports whether the error was such a page's.
//
// A container whose guest was never up is not kept: it was started on a
// snapshot file (`tabc restore`), no page has been the container yet,
// and a file this page cannot resume is the container's failure, to be
// told to whoever started it.
func (s *session) resumeFailed(socket *websocket.Conn, message string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.phase != phaseResuming || s.socket != socket || !s.up {
		return false
	}
	s.socket = nil
	s.setPhase(phaseParked)
	s.logf("a page could not resume the guest, which stays parked: %s", message)
	return true
}

// left is called when the page on socket has gone away. A page that is
// the container takes the container with it. A page that was let go
// after parking does not, and nor does one that left before it had
// restored the snapshot.
func (s *session) left(socket *websocket.Conn) {
	s.mu.Lock()
	if s.socket != socket {
		s.mu.Unlock()
		return
	}
	if s.phase == phaseResuming {
		s.socket = nil
		s.setPhase(phaseParked)
		s.mu.Unlock()
		s.logf("the page went away before the guest resumed, which stays parked")
		return
	}
	s.mu.Unlock()

	s.endPark(parkOutcome{err: errPageLeft})
	close(s.gone)
}

// holdSignal keeps a signal for a container that has no page to take
// it, to be sent to the page that resumes the guest. It reports whether
// the signal was held; if not, a page is there and the caller sends the
// signal.
func (s *session) holdSignal(name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.phase == phaseLive {
		return false
	}
	s.heldSignals = append(s.heldSignals, name)
	return true
}

// waitLive waits until a page is the container: not while the guest is
// being parked, is parked or is being restored, when what is sent to a
// page would reach a guest that has stopped or none at all.
func (s *session) waitLive() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for s.phase != phaseLive {
		s.changed.Wait()
	}
}

// parking is the supervisor's side of saving a container's guest: the
// control request that asks for it, and the snapshot a page stores and
// a page that resumes fetches.
type parking struct {
	conversation *session
	logf         func(format string, args ...any)

	// own is the file the guest is kept in while the container is parked
	// between pages, and limit the most bytes of guest a page may store.
	own   string
	limit int64

	// running says whether the container's program has been started, and
	// headless that the container's page is in tabc's own browser, where
	// no other browser can open the page.
	running  func() bool
	headless bool
	// describe returns the header of a snapshot file of this container.
	describe func() snapshot.Header
	// stopped is told when a park that was to end the container has
	// saved the guest.
	stopped chan struct{}

	// busy is held for the whole of one park: the file below is that
	// park's.
	busy sync.Mutex

	mu sync.Mutex
	// encoding is the content encoding the guest in own was stored
	// under, empty for none.
	encoding string
	// file is where the park in progress saves the guest, as a snapshot
	// file: empty for own.
	file string
	// started is the snapshot file the container was started on (`tabc
	// restore`), until a page has resumed from it. The file is served as
	// it lies and is the user's: it is never copied or removed.
	started *snapshot.File
}

// newParking returns the parking of a container whose own snapshot is
// kept at own.
func newParking(conversation *session, own string, limit int64, logf func(string, ...any)) *parking {
	return &parking{
		conversation: conversation,
		logf:         logf,
		own:          own,
		limit:        limit,
		running:      func() bool { return false },
		describe:     func() snapshot.Header { return snapshot.Header{} },
		stopped:      make(chan struct{}, 1),
	}
}

// ownSnapshotPath returns where a container's own snapshot is kept: a
// file of the user's cache, on disk, or in the container's state
// directory when the user has no cache directory.
func ownSnapshotPath(dir, id string) string {
	cache, err := os.UserCacheDir()
	if err != nil {
		return filepath.Join(dir, snapshotFile)
	}
	return filepath.Join(cache, parkedCacheName, parkedDirName, id+parkedSuffix)
}

// ParkRequest is what `tabc park` asks of a supervisor.
type ParkRequest struct {
	// File is the snapshot file to save the guest to. Empty parks the
	// container between pages: the guest stops, and resumes in the next
	// browser to open the container's address.
	File string `json:"file,omitempty"`
	// Stop ends the container once the guest is in File. Without it the
	// container runs on.
	Stop bool `json:"stop,omitempty"`
}

// handle serves one park request on a control connection: after the
// request's line comes the request as a line of JSON, and the answer is
// "ok" and a line of the page's numbers, or the reason the guest was not
// saved.
func (p *parking) handle(connection net.Conn, reader *bufio.Reader, _ []string) {
	connection.SetDeadline(time.Now().Add(parkTimeout + controlTimeout))

	var request ParkRequest
	line, err := reader.ReadString('\n')
	if err == nil {
		err = json.Unmarshal([]byte(line), &request)
	}
	if err != nil {
		fmt.Fprintf(connection, "a park request that cannot be read: %v\n", err)
		return
	}

	stats, err := p.park(request)
	if err != nil {
		fmt.Fprintln(connection, err.Error())
		return
	}
	encoded, err := json.Marshal(stats)
	if err != nil {
		fmt.Fprintln(connection, err.Error())
		return
	}
	fmt.Fprintln(connection, answerOK)
	fmt.Fprintln(connection, string(encoded))

	// The container ends only after its user has the answer.
	if request.Stop {
		p.stopped <- struct{}{}
	}
}

// park has the page save the guest as a request asks, if the request is
// one this container can serve.
func (p *parking) park(request ParkRequest) (Stats, error) {
	switch {
	case !p.running():
		return nil, errNotRunning
	case request.Stop && request.File == "":
		return nil, errStopNeedsFile
	case request.File == "" && p.headless:
		return nil, errHeadlessMove
	}

	// One park at a time.
	if !p.busy.TryLock() {
		return nil, errParkBusy
	}
	defer p.busy.Unlock()
	p.mu.Lock()
	p.file = request.File
	p.mu.Unlock()

	// A guest saved to a file runs on unless the container is to end.
	kind := parkStops
	if request.File != "" && !request.Stop {
		kind = parkRunsOn
	}
	return p.conversation.park(parkTimeout, kind)
}

// serveSnapshot is the snapshot on the page's server: a page that was
// asked to park stores the snapshot with PUT, and a page that was told
// to restore fetches it with GET.
func (p *parking) serveSnapshot(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPut:
		if !p.conversation.inPhase(phaseParking) {
			http.Error(w, errSnapshotState.Error(), http.StatusConflict)
			return
		}
		encoding := r.Header.Get(headerContentEncoding)
		if encoding != "" && encoding != encodingGzip {
			http.Error(w, "a snapshot is stored as it is or under gzip", http.StatusUnsupportedMediaType)
			return
		}
		if err := p.store(http.MaxBytesReader(w, r.Body, p.limit), encoding); err != nil {
			p.logf("storing the snapshot: %v", err)
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)

	case http.MethodGet:
		if !p.conversation.inPhase(phaseResuming) {
			http.Error(w, errSnapshotState.Error(), http.StatusNotFound)
			return
		}
		p.serveGuest(w, r)

	default:
		http.Error(w, "the snapshot is stored with PUT and fetched with GET", http.StatusMethodNotAllowed)
	}
}

// serveGuest answers a page that resumes with the guest's bytes, under
// the encoding they were stored in, so the page's browser undoes it:
// from the snapshot file the container was started on, or from the
// container's own snapshot.
func (p *parking) serveGuest(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	started := p.started
	encoding := p.encoding
	p.mu.Unlock()

	if started != nil {
		encoding = started.Header.Encoding
	}
	if encoding != "" {
		w.Header().Set(headerContentEncoding, encoding)
	}
	if started != nil {
		http.ServeContent(w, r, "", time.Time{}, started.Guest())
		return
	}
	http.ServeFile(w, r, p.own)
}

// store writes the guest a page saved: to the snapshot file the park in
// progress names, or to the container's own snapshot. Either file takes
// its name only once it is whole.
func (p *parking) store(body io.Reader, encoding string) error {
	p.mu.Lock()
	file := p.file
	p.mu.Unlock()

	// A snapshot file of the user's, with the container's plan in front
	// of the guest.
	if file != "" {
		header := p.describe()
		header.Encoding = encoding
		written, err := snapshot.Create(file, header, body)
		if err != nil {
			return err
		}
		p.logf("guest saved to %s: %d bytes %s", file, written, encoding)
		return nil
	}

	// The container's own snapshot: the guest's bytes alone, with the
	// encoding remembered.
	if err := os.MkdirAll(filepath.Dir(p.own), parkedDirMode); err != nil {
		return err
	}
	temporary := p.own + temporarySuffix
	out, err := os.OpenFile(temporary, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, snapshotMode)
	if err != nil {
		return err
	}
	written, err := io.Copy(out, body)
	if closeErr := out.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		os.Remove(temporary)
		return err
	}
	if err := os.Rename(temporary, p.own); err != nil {
		os.Remove(temporary)
		return err
	}
	p.mu.Lock()
	p.encoding = encoding
	p.mu.Unlock()
	p.logf("snapshot stored: %d bytes %s", written, encoding)
	return nil
}

// startOn starts the container parked on a snapshot file (`tabc
// restore`): the first page to connect resumes the guest in the file.
func (p *parking) startOn(file string) error {
	opened, err := snapshot.Open(file)
	if err != nil {
		return err
	}
	p.mu.Lock()
	p.started = opened
	p.mu.Unlock()

	p.conversation.mu.Lock()
	p.conversation.setPhase(phaseParked)
	p.conversation.mu.Unlock()
	return nil
}

// discard forgets the snapshot a page resumed from, which is stale from
// that moment: the guest has run on. The container's own snapshot is
// removed. A snapshot file the container was started on is closed and
// left where it is.
func (p *parking) discard() {
	p.mu.Lock()
	started := p.started
	p.started = nil
	p.mu.Unlock()
	if started != nil {
		started.Close()
	}

	if err := os.Remove(p.own); err != nil && !errors.Is(err, os.ErrNotExist) {
		p.logf("removing the snapshot: %v", err)
	}
}

// ParkResult is what `tabc park` learns from the supervisor.
type ParkResult struct {
	// Stats are the page's times, in milliseconds, and the snapshot's
	// size, in bytes.
	Stats Stats
}

// Park asks the supervisor listening at path to save the container's
// guest as request says: between pages, or to a snapshot file.
func Park(path string, request ParkRequest) (ParkResult, error) {
	var result ParkResult
	encoded, err := json.Marshal(request)
	if err != nil {
		return result, err
	}

	connection, err := dialControl(path)
	if err != nil {
		return result, err
	}
	defer connection.Close()
	connection.SetDeadline(time.Now().Add(parkTimeout + controlTimeout))

	// The request's line, then the request.
	if _, err := fmt.Fprintf(connection, "%s\n%s\n", requestPark, encoded); err != nil {
		return result, err
	}
	reader := bufio.NewReader(connection)
	if err := readAnswer(reader); err != nil {
		return result, err
	}

	// After the answer, one line of the page's numbers.
	line, err := reader.ReadString('\n')
	if err != nil {
		return result, fmt.Errorf("the supervisor did not say how the park went: %w", err)
	}
	err = json.Unmarshal([]byte(line), &result.Stats)
	return result, err
}
