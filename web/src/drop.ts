// Drop: turn what someone drags onto the page (a folder, loose files or a
// .zip) into the .tar.gz an upload URL takes. Everything happens in the
// browser; nothing but the archive leaves it.

export interface DropFile { path: string; blob: Blob }
export interface Packed { name: string; files: number; bytes: number; archive: Blob; hasIndex: boolean }

// Files a computer adds on its own; never part of a site.
const junk = /(^|\/)(\.DS_Store|Thumbs\.db|desktop\.ini|\._[^/]*)$|(^|\/)(__MACOSX|\.git)(\/|$)/;

// ---------- reading a drop ----------

type FsEntry = { isFile: boolean; isDirectory: boolean; name: string; fullPath: string };
type FsFile = FsEntry & { file(ok: (f: File) => void, bad: (e: unknown) => void): void };
type FsDir = FsEntry & { createReader(): { readEntries(ok: (e: FsEntry[]) => void, bad: (e: unknown) => void): void } };

async function walk(entry: FsEntry, out: DropFile[]) {
  if (entry.isFile) {
    const f = await new Promise<File>((ok, bad) => (entry as FsFile).file(ok, bad));
    out.push({ path: entry.fullPath.replace(/^\/+/, ""), blob: f });
    return;
  }
  if (!entry.isDirectory) return;
  const reader = (entry as FsDir).createReader();
  // readEntries hands out a directory in batches until it returns none.
  for (;;) {
    const batch = await new Promise<FsEntry[]>((ok, bad) => reader.readEntries(ok, bad));
    if (!batch.length) break;
    for (const e of batch) await walk(e, out);
  }
}

// fromDataTransfer reads a drag: folders (walked), files, and .zip files
// (unpacked). It returns the files and a name for the site.
export async function fromDataTransfer(dt: DataTransfer): Promise<{ files: DropFile[]; name: string }> {
  const entries: FsEntry[] = [];
  for (const item of Array.from(dt.items)) {
    if (item.kind !== "file") continue;
    const e = (item as DataTransferItem & { webkitGetAsEntry?: () => FsEntry | null }).webkitGetAsEntry?.();
    if (e) entries.push(e);
  }
  if (!entries.length) return fromFiles(Array.from(dt.files));
  if (entries.length === 1 && entries[0].isFile && /\.zip$/i.test(entries[0].name)) {
    const f = await new Promise<File>((ok, bad) => (entries[0] as FsFile).file(ok, bad));
    return { files: await unzip(f), name: baseName(f.name) };
  }
  const files: DropFile[] = [];
  for (const e of entries) await walk(e, files);
  const name = entries.length === 1 ? entries[0].name : "";
  return { files, name: baseName(name) };
}

// fromFiles reads a file picker: a folder picker's files carry their
// path; a lone .zip is unpacked.
export async function fromFiles(list: File[]): Promise<{ files: DropFile[]; name: string }> {
  if (list.length === 1 && /\.zip$/i.test(list[0].name)) {
    return { files: await unzip(list[0]), name: baseName(list[0].name) };
  }
  const files = list.map((f) => ({ path: (f.webkitRelativePath || f.name).replace(/^\/+/, ""), blob: f as Blob }));
  const top = list[0]?.webkitRelativePath?.split("/")[0] ?? "";
  return { files, name: baseName(top || (list.length === 1 ? list[0].name : "")) };
}

function baseName(n: string) {
  return n.replace(/\.(zip|html?)$/i, "");
}

// siteName makes a service name out of a folder name.
export function siteName(n: string): string {
  const s = n.toLowerCase().normalize("NFKD").replace(/[̀-ͯ]/g, "")
    .replace(/[^a-z0-9]+/g, "-").replace(/^-+|-+$/g, "").slice(0, 40).replace(/-+$/, "");
  return /^[a-z0-9]/.test(s) ? s : "site";
}

// tidy drops junk and the folder every file sits in, so the site's
// index.html ends up at the top. A single HTML file becomes index.html.
export function tidy(files: DropFile[]): DropFile[] {
  let fs = files.filter((f) => f.path && !junk.test(f.path) && !f.path.endsWith("/"));
  if (fs.length === 1 && /\.html?$/i.test(fs[0].path)) return [{ path: "index.html", blob: fs[0].blob }];
  for (;;) {
    if (fs.some((f) => f.path === "index.html" || !f.path.includes("/"))) break;
    const top = fs[0]?.path.split("/")[0];
    if (!top || !fs.every((f) => f.path.startsWith(top + "/"))) break;
    fs = fs.map((f) => ({ ...f, path: f.path.slice(top.length + 1) }));
  }
  return fs;
}

// ---------- .zip ----------

const u16 = (v: DataView, o: number) => v.getUint16(o, true);
const u32 = (v: DataView, o: number) => v.getUint32(o, true);

// unzip reads a .zip's central directory and inflates each file with the
// browser's own DecompressionStream.
export async function unzip(file: Blob): Promise<DropFile[]> {
  const tailLen = Math.min(file.size, 65_557);
  const tail = new DataView(await file.slice(file.size - tailLen).arrayBuffer());
  let eocd = -1;
  for (let i = tailLen - 22; i >= 0; i--) if (u32(tail, i) === 0x06054b50) { eocd = i; break; }
  if (eocd < 0) throw new Error("This isn't a .zip file, or it's damaged.");
  const count = u16(tail, eocd + 10);
  const cdSize = u32(tail, eocd + 12);
  const cdOff = u32(tail, eocd + 16);
  if (cdOff === 0xffffffff || count === 0xffff) throw new Error("Zip64 archives aren't supported: drop the folder instead.");
  const cd = new DataView(await file.slice(cdOff, cdOff + cdSize).arrayBuffer());
  const dec = new TextDecoder();
  const out: DropFile[] = [];
  let p = 0;
  for (let n = 0; n < count; n++) {
    if (u32(cd, p) !== 0x02014b50) throw new Error("The .zip's file list is damaged.");
    const method = u16(cd, p + 10);
    const csize = u32(cd, p + 20);
    const nameLen = u16(cd, p + 28), extraLen = u16(cd, p + 30), commentLen = u16(cd, p + 32);
    const local = u32(cd, p + 42);
    const name = dec.decode(new Uint8Array(cd.buffer, cd.byteOffset + p + 46, nameLen)).replace(/\\/g, "/");
    p += 46 + nameLen + extraLen + commentLen;
    if (name.endsWith("/")) continue;
    const lh = new DataView(await file.slice(local, local + 30).arrayBuffer());
    if (u32(lh, 0) !== 0x04034b50) throw new Error(`The .zip is damaged at ${name}.`);
    const start = local + 30 + u16(lh, 26) + u16(lh, 28);
    const raw = file.slice(start, start + csize);
    let blob: Blob;
    if (method === 0) blob = raw;
    else if (method === 8) blob = await new Response(raw.stream().pipeThrough(new DecompressionStream("deflate-raw"))).blob();
    else throw new Error(`${name} uses a compression this page can't read; drop the folder instead.`);
    out.push({ path: name.replace(/^\/+/, ""), blob });
  }
  return out;
}

// ---------- .tar.gz ----------

const enc = new TextEncoder();
type U8 = Uint8Array<ArrayBuffer>;
const utf8 = (s: string): U8 => new Uint8Array(enc.encode(s));

function header(name: U8, size: number, type: string, prefix?: U8): U8 {
  const h = new Uint8Array(512);
  const put = (s: string | U8, at: number) => h.set(typeof s === "string" ? utf8(s) : s, at);
  const oct = (v: number, len: number) => v.toString(8).padStart(len - 1, "0");
  put(name, 0);
  put(oct(0o644, 8), 100);
  put(oct(0, 8), 108);
  put(oct(0, 8), 116);
  put(oct(size, 12), 124);
  put(oct(Math.floor(Date.now() / 1000), 12), 136);
  put("        ", 148);
  put(type, 156);
  put("ustar\u000000", 257);
  if (prefix) put(prefix, 345);
  let sum = 0;
  for (const b of h) sum += b;
  put(oct(sum, 7) + "\u0000", 148);
  return h;
}

// names fits a path into ustar's name and prefix fields; null when only a
// PAX header can carry it.
function names(path: string): { name: U8; prefix?: U8 } | null {
  const b = utf8(path);
  if (b.length <= 100) return { name: b };
  for (let i = path.lastIndexOf("/"); i > 0; i = path.lastIndexOf("/", i - 1)) {
    const pre = utf8(path.slice(0, i)), nm = utf8(path.slice(i + 1));
    if (pre.length <= 155 && nm.length <= 100) return { name: nm, prefix: pre };
  }
  return null;
}

const pad = (n: number) => new Uint8Array((512 - (n % 512)) % 512);

function paxPath(path: string): BlobPart[] {
  const body = (len: number) => `${len} path=${path}\n`;
  let len = utf8(body(0)).length;
  while (utf8(body(len)).length !== len) len = utf8(body(len)).length;
  const rec = utf8(body(len));
  return [header(utf8("PaxHeader"), rec.length, "x"), rec, pad(rec.length)];
}

// pack builds the .tar.gz of files, gzip by CompressionStream.
export async function pack(files: DropFile[], name: string): Promise<Packed> {
  const parts: BlobPart[] = [];
  let bytes = 0;
  for (const f of files) {
    const n = names(f.path);
    if (n) parts.push(header(n.name, f.blob.size, "0", n.prefix));
    else parts.push(...paxPath(f.path), header(utf8(f.path.slice(-100)), f.blob.size, "0"));
    parts.push(f.blob, pad(f.blob.size));
    bytes += f.blob.size;
  }
  parts.push(new Uint8Array(1024));
  const tar = new Blob(parts);
  const archive = await new Response(tar.stream().pipeThrough(new CompressionStream("gzip"))).blob();
  return { name, files: files.length, bytes, archive, hasIndex: files.some((f) => f.path === "index.html") };
}

// send PUTs an archive to an upload URL (its path, so it stays on this
// origin), reporting progress. It answers the deploy the server started.
export function send(url: string, archive: Blob, onProgress: (sent: number) => void): Promise<{ operation: string }> {
  const path = new URL(url, location.href).pathname;
  return new Promise((ok, bad) => {
    const x = new XMLHttpRequest();
    x.open("PUT", path);
    x.setRequestHeader("Content-Type", "application/gzip");
    x.upload.onprogress = (e) => onProgress(e.loaded);
    x.onerror = () => bad(new Error("The upload was cut off. Check the connection and drop again."));
    x.onload = () => {
      let data: { operation?: string; error?: { message?: string; hint?: string } } | null = null;
      try { data = JSON.parse(x.responseText); } catch { /* not JSON */ }
      if (x.status >= 200 && x.status < 300 && data?.operation) ok({ operation: data.operation });
      else bad(new Error(data?.error?.message ?? `Upload failed (${x.status})`));
    };
    x.send(archive);
  });
}

export function size(n: number): string {
  if (n < 1024) return `${n} B`;
  if (n < 1024 ** 2) return `${(n / 1024).toFixed(0)} KB`;
  if (n < 1024 ** 3) return `${(n / 1024 ** 2).toFixed(1)} MB`;
  return `${(n / 1024 ** 3).toFixed(2)} GB`;
}
