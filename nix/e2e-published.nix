# The runtime built on the kernel unkernel publishes (flake.nix,
# `tabc-published`), end to end in a real headless Chromium. Three
# things are checked: the kernel the page loads is the npm package's
# file, a program without a terminal runs with its three pipes, and
# parking that container is refused with the container left running.
{
  pkgs,
  tabc,
  bundle,
}:
let
  unkernel = tabc.share.unkernel;
in
assert unkernel.kernel == "published";
pkgs.runCommand "tabc-e2e-published"
  {
    nativeBuildInputs = [
      tabc
      pkgs.jq
    ];
  }
  ''
    # A bundle of its own per case: the same root file system, and a
    # config.json with the case's program.
    bundle_for() {
      local name=$1
      shift
      mkdir -p bundles/$name
      ln -s ${bundle}/rootfs bundles/$name/rootfs
      # After "--" every word is the program's, "-c" included.
      jq '.process.args = $ARGS.positional' --args -- "$@" \
        < ${bundle}/config.json > bundles/$name/config.json
    }

    # The mirror a page is sent to serves the npm package's own file,
    # so the kernel tabc serves has to be that file.
    echo "the kernel is the published one"
    mkdir npm
    tar -xzf ${unkernel.tarball} -C npm
    cmp ${unkernel}/unkernel.wasm npm/package/dist/unkernel.wasm

    # A program on pipes: its output, its error output apart from the
    # output, its input to the end, and its exit status.
    echo "a program on pipes"
    bundle_for pipes sh -c 'cat; echo err >&2; exit 7'
    status=0
    echo from the host | tabc --root "$PWD/state" run --bundle bundles/pipes pipes > out.txt 2> err.txt || status=$?
    test "$status" = 7
    test "$(cat out.txt)" = "from the host"
    test "$(cat err.txt)" = err

    # The published kernel keeps only a terminal's program through a
    # restore. A park of a program on pipes would save a guest whose
    # program no restore could reach, so the page refuses, with and
    # without --stop, and the container counts on.
    echo "park is refused, and the container runs on"
    bundle_for counter sh -c 'i=0; while true; do i=$((i+1)); echo $i; sleep 0.5; done'
    tabc --root "$PWD/state" run --bundle bundles/counter counter < /dev/null > counter.out 2> counter.err &
    lines() {
      wc -l < "$1"
    }
    until [ "$(lines counter.out)" -ge 3 ]; do
      sleep 0.1
    done
    for stop in "" --stop; do
      status=0
      tabc --root "$PWD/state" park $stop counter "$PWD/refused.snap" 2> refused.txt || status=$?
      test "$status" != 0
      grep -q "on pipes" refused.txt
      test ! -e refused.snap
    done
    seen=$(lines counter.out)
    until [ "$(lines counter.out)" -gt "$seen" ]; do
      sleep 0.1
    done
    tabc --root "$PWD/state" state counter | jq -e '.status == "running"' > /dev/null
    tabc --root "$PWD/state" kill counter KILL
    wait

    touch $out
  ''
