// Replace the guest tools (kwbox) in a kernel bundle's base system.
//
//   node replace-kwbox.mjs <bundle.wasm> <kwbox> <out.wasm>
//
// A kernel bundle is a WebAssembly module, and the base system the
// kernel boots from is a cpio archive in the module's custom section
// "unkernel.initrd". This script rewrites that one section with one
// file of the archive replaced, and copies every other byte of the
// module as it is.
import { readFile, writeFile } from "node:fs/promises";

// The custom section the base system is in, and the archive's entry
// for the guest tools.
const INITRD_SECTION = "unkernel.initrd";
const KWBOX_ENTRY = "kw/layer/usr/bin/kwbox";

// A WebAssembly module: a magic and a version, then sections. A section
// is an id, its size as an unsigned LEB128, and that many bytes. A
// custom section (id 0) starts with its name, length first.
const WASM_HEADER_SIZE = 8;
const CUSTOM_SECTION_ID = 0;
const LEB_CONTINUE = 0x80;
const LEB_PAYLOAD = 0x7f;
const LEB_BITS = 7;

// A cpio archive in the "new ASCII" format: each entry is a header of
// 110 characters, the entry's name and the entry's data, the header
// with the name and the data each padded to 4 bytes. A header is a
// magic of 6 characters and 13 fields of 8 hexadecimal digits.
const CPIO_MAGIC = "070701";
const CPIO_HEADER_SIZE = 110;
const CPIO_FIELD_SIZE = 8;
const CPIO_FILESIZE_AT = 54;
const CPIO_NAMESIZE_AT = 94;
const CPIO_ALIGN = 4;
const CPIO_TRAILER = "TRAILER!!!";
const HEX = 16;

const latin1 = new TextDecoder("latin1");
const utf8 = new TextEncoder();

// Read an unsigned LEB128 at `at`, and say where the number ends.
function readLeb(bytes, at) {
  let value = 0;
  let shift = 0;
  for (;;) {
    const byte = bytes[at++];
    value += (byte & LEB_PAYLOAD) * 2 ** shift;
    if ((byte & LEB_CONTINUE) === 0) {
      return { value, end: at };
    }
    shift += LEB_BITS;
  }
}

function writeLeb(value) {
  const out = [];
  do {
    const rest = Math.floor(value / 2 ** LEB_BITS);
    out.push((value % 2 ** LEB_BITS) | (rest > 0 ? LEB_CONTINUE : 0));
    value = rest;
  } while (value > 0);
  return Uint8Array.from(out);
}

function concat(parts) {
  const out = new Uint8Array(parts.reduce((sum, part) => sum + part.length, 0));
  let at = 0;
  for (const part of parts) {
    out.set(part, at);
    at += part.length;
  }
  return out;
}

const pad = (length) => new Uint8Array((CPIO_ALIGN - (length % CPIO_ALIGN)) % CPIO_ALIGN);

// Return the archive with the data of the entry `name` replaced.
function replaceEntry(cpio, name, data) {
  const parts = [];
  let at = 0;
  let replaced = 0;
  while (at < cpio.length) {
    const header = latin1.decode(cpio.subarray(at, at + CPIO_HEADER_SIZE));
    if (!header.startsWith(CPIO_MAGIC)) {
      throw new Error(`not a cpio entry at byte ${at} of the base system`);
    }
    const field = (offset) => parseInt(header.slice(offset, offset + CPIO_FIELD_SIZE), HEX);
    const fileSize = field(CPIO_FILESIZE_AT);
    const nameSize = field(CPIO_NAMESIZE_AT);

    // The name ends with a NUL, which the name's size counts.
    const nameEnd = at + CPIO_HEADER_SIZE + nameSize;
    const entryName = latin1.decode(cpio.subarray(at + CPIO_HEADER_SIZE, nameEnd - 1));
    const dataAt = nameEnd + pad(CPIO_HEADER_SIZE + nameSize).length;
    const next = dataAt + fileSize + pad(fileSize).length;

    if (entryName !== name) {
      parts.push(cpio.subarray(at, next));
    } else {
      const size = data.length.toString(HEX).padStart(CPIO_FIELD_SIZE, "0");
      const edited =
        header.slice(0, CPIO_FILESIZE_AT) + size + header.slice(CPIO_FILESIZE_AT + CPIO_FIELD_SIZE);
      parts.push(utf8.encode(edited), cpio.subarray(at + CPIO_HEADER_SIZE, dataAt), data, pad(data.length));
      replaced++;
    }

    at = next;
    if (entryName === CPIO_TRAILER) {
      // What follows the trailer is padding, kept as it is.
      parts.push(cpio.subarray(at));
      break;
    }
  }
  if (replaced !== 1) {
    throw new Error(`the base system has ${replaced} entries named ${name}, not one`);
  }
  return concat(parts);
}

// Return the module with the custom section `name` given new content
// by `edit`.
function editCustomSection(wasm, name, edit) {
  const parts = [wasm.subarray(0, WASM_HEADER_SIZE)];
  let at = WASM_HEADER_SIZE;
  let edited = 0;
  while (at < wasm.length) {
    const id = wasm[at];
    const size = readLeb(wasm, at + 1);
    const end = size.end + size.value;

    let sectionName = null;
    let content = null;
    if (id === CUSTOM_SECTION_ID) {
      const nameSize = readLeb(wasm, size.end);
      content = nameSize.end + nameSize.value;
      sectionName = latin1.decode(wasm.subarray(nameSize.end, content));
    }

    if (sectionName !== name) {
      parts.push(wasm.subarray(at, end));
    } else {
      const body = concat([wasm.subarray(size.end, content), edit(wasm.subarray(content, end))]);
      parts.push(Uint8Array.of(id), writeLeb(body.length), body);
      edited++;
    }
    at = end;
  }
  if (edited !== 1) {
    throw new Error(`the bundle has ${edited} sections named ${name}, not one`);
  }
  return concat(parts);
}

const [bundlePath, kwboxPath, outPath] = process.argv.slice(2);
const bundle = new Uint8Array(await readFile(bundlePath));
const kwbox = new Uint8Array(await readFile(kwboxPath));

const out = editCustomSection(bundle, INITRD_SECTION, (cpio) => replaceEntry(cpio, KWBOX_ENTRY, kwbox));

// The result must still be a module the browser takes.
new WebAssembly.Module(out);
await writeFile(outPath, out);
