package dockerapi

import (
	"encoding/json"
	"reflect"
	"testing"
)

// TestCreateRequestSysctls checks that the kernel parameters of a
// `docker run --sysctl` reach the engine's description of the
// container. The request is decoded from the JSON a Docker client
// sends.
func TestCreateRequestSysctls(t *testing.T) {
	const body = `{"Image": "alpine", "HostConfig": {"Sysctls": {"kernel.randomize_va_space": "0"}}}`

	var request createRequest
	if err := json.Unmarshal([]byte(body), &request); err != nil {
		t.Fatal(err)
	}
	spec, err := request.spec("box")
	if err != nil {
		t.Fatal(err)
	}

	want := map[string]string{"kernel.randomize_va_space": "0"}
	if !reflect.DeepEqual(spec.Sysctls, want) {
		t.Errorf("kernel parameters %v, want %v", spec.Sysctls, want)
	}
}
