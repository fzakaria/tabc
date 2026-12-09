# unkernel: a Linux kernel compiled to WebAssembly, with the JavaScript
# SDK that boots it (https://github.com/pithings/unkernel). The npm
# package carries the kernel prebuilt, base system included, so there is
# nothing to build.
#
# The page loads four files of it: the browser entry, the chunk the
# entry imports, and the kernel twice over, built for one CPU and for
# several. The Node entry, the CLI and the GPU renderers stay behind: a
# container's page draws nothing.
#
# `kernel` says which kernel and SDK come out:
#
#   "patched"    tabc's own: the two patches below, which keep a
#                program on pipes through a park and a restore.
#   "published"  the files of the npm package, byte for byte. Whoever
#                serves the kernel to many pages can then send the
#                pages to a mirror of the npm package for it, which is
#                what tabernetes does. The page runs a program on
#                pipes in a session a restore would end, and refuses
#                to park that container (page/guest.js).
{
  pkgs,
  kernel ? "patched",
}:
assert builtins.elem kernel [
  "patched"
  "published"
];
let
  patched = kernel == "patched";

  version = "0.3.0-261208-e33fa0c";

  tarball = pkgs.fetchurl {
    url = "https://registry.npmjs.org/unkernel/-/unkernel-${version}.tgz";
    sha256 = "09j9l9w5ygw9kbhi68q2dd9iwjlbl21gz43s9cbn7afbcqn0y58b";
  };

  # PATCHED: remove `source`, `kwbox`, both patches under ./unkernel and
  # replace-kwbox.mjs once unkernel keeps a program on pipes through a
  # snapshot restore: https://github.com/pithings/unkernel/issues/102
  #
  # unkernel keeps a program through a restore only when the program is
  # on a terminal. A container without `-t` runs its program on three
  # pipes, and a restore would hang that program up, so tabc could park
  # no container but one with a terminal. The two patches give pipe
  # sessions what terminal sessions have:
  #
  #   kwtty-pipe-detach.patch  the guest's side, in kwtty, the program
  #                            that relays a session to the host. kwtty
  #                            is part of kwbox, a file of the base
  #                            system the kernel bundle carries.
  #   sdk-pipe-detach.patch    the host's side, in the SDK's built
  #                            JavaScript: spawn() takes `detachable`
  #                            for pipes, a snapshot lists the session
  #                            and attach() takes the session over.
  #
  # The kernel is not rebuilt. kwbox is built from unkernel's source at
  # the commit the npm package was built from, as unkernel's own
  # guest/base/build.sh builds it, and replace-kwbox.mjs puts that one
  # file into the base system of both kernels.
  source = pkgs.fetchFromGitHub {
    owner = "pithings";
    repo = "unkernel";
    # The commit `version` ends in.
    rev = "e33fa0cd7c874eda0f3d586eb58832b14ccea7b1";
    hash = "sha256-1vIbqiyXrWKUOGOtBlUBYZsfxSmrdBIg7Yq/UEcKF8w=";
  };

  # The guest tools unkernel links into kwbox, each with its main
  # renamed, and the flags unkernel compiles guest programs with: a
  # static aarch64 musl program, whatever the host is.
  kwboxTools = [
    "kwvsock"
    "kwshm"
    "kwtty"
    "kw9p"
    "kwwasi"
    "kwcmd"
    "kwhotplug"
  ];
  guestCc = "zig cc -target aarch64-linux-musl -mcpu=generic -static -O2 -s -ffile-prefix-map=$PWD/=";

  kwbox =
    pkgs.runCommand "tabc-unkernel-kwbox-${version}"
      {
        nativeBuildInputs = [ pkgs.zig ];
      }
      ''
        cp -r ${source}/guest/src guest-src
        chmod -R u+w guest-src
        mkdir -p guest gl/bridge obj
        mv guest-src guest/src
        cp ${source}/gl/bridge/vtest-bridge.c gl/bridge/
        patch -p1 < ${./unkernel/kwtty-pipe-detach.patch}

        # zig keeps what it compiles, the C library included, in a
        # cache, which has to be somewhere the build can write.
        export ZIG_GLOBAL_CACHE_DIR=$TMPDIR/zig-cache
        export ZIG_LOCAL_CACHE_DIR=$TMPDIR/zig-cache

        for tool in ${toString kwboxTools}; do
          ${guestCc} -c -Dmain=''${tool}_main -o obj/$tool.o guest/src/$tool.c
        done
        ${guestCc} -c -DVTEST_BRIDGE_STREAM_ONLY -Dmain=vtest_bridge_main \
          -o obj/vtest-bridge.o gl/bridge/vtest-bridge.c
        ${guestCc} -o $out guest/src/kwbox.c obj/*.o
      '';

  # The package carries the one-CPU kernel, and the several-CPU kernel
  # as a binary difference from the one-CPU kernel. The SDK applies the
  # difference in the page at every boot, which takes about 150 ms.
  # This script applies the difference once, here, with the SDK's own
  # function.
  deriveSmp = pkgs.writeText "derive-smp.mjs" ''
    import { readFile, writeFile } from "node:fs/promises";

    const [sdk, bundle, out] = process.argv.slice(2);
    const { smpKernelFromBundle } = await import(sdk);

    const smp = await smpKernelFromBundle(new Uint8Array(await readFile(bundle)));
    if (smp === undefined) {
      throw new Error("the kernel bundle carries no several-CPU kernel");
    }
    await writeFile(out, smp);
  '';
in
pkgs.runCommand "tabc-unkernel-${version}"
  {
    nativeBuildInputs = [ pkgs.nodejs ];
    passthru = { inherit version tarball kernel; };
  }
  ''
    mkdir -p unpack $out/_chunks
    tar -xzf ${tarball} -C unpack

    ${pkgs.lib.optionalString patched ''
      # PATCHED: the host's side of pipe sessions that survive a restore.
      patch -p1 -d unpack/package < ${./unkernel/sdk-pipe-detach.patch}
    ''}

    cp unpack/package/dist/web.mjs $out/web.mjs
    cp unpack/package/dist/_chunks/core.mjs $out/_chunks/core.mjs

    # The several-CPU kernel is made from the bundle as the package
    # carries it: the difference is against those bytes.
    node ${deriveSmp} "$out/_chunks/core.mjs" unpack/package/dist/unkernel.wasm unkernel-smp.wasm

    ${
      if patched then
        ''
          # PATCHED: the guest's side, into the base system of each kernel.
          node ${./unkernel/replace-kwbox.mjs} unpack/package/dist/unkernel.wasm ${kwbox} $out/unkernel.wasm
          node ${./unkernel/replace-kwbox.mjs} unkernel-smp.wasm ${kwbox} $out/unkernel-smp.wasm
        ''
      else
        ''
          # The published kernel, and the several-CPU kernel as the
          # SDK itself would derive it in the page.
          cp unpack/package/dist/unkernel.wasm $out/unkernel.wasm
          cp unkernel-smp.wasm $out/unkernel-smp.wasm
        ''
    }

    # The kernel is GPL-2.0 and the SDK MIT; both licenses and the notices
    # of what the package carries travel with the files.
    cp unpack/package/LICENSE unpack/package/LICENSE-MIT unpack/package/THIRD-PARTY.md $out/
    echo ${version} > $out/VERSION
  ''
