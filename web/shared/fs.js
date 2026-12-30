// An in-memory file system with the part of Node's fs API that a Go program
// compiled for js/wasm calls. Every exercise has one of its own.

const constants = {
  O_RDONLY: 0, O_WRONLY: 1, O_RDWR: 2, O_CREAT: 64, O_EXCL: 128, O_TRUNC: 512, O_APPEND: 1024, O_DIRECTORY: 65536,
};
const DIR = 0o040000;
const FILE = 0o100000;

function failure(code, path) {
  const err = new Error(`${code}: ${path}`);
  err.code = code;
  return err;
}

export class MemoryFS {
  constructor(files = {}, cwd = '/') {
    this.cwd = cwd;
    this.nodes = new Map([['/', { dir: true, at: Date.now(), ino: 1 }]]);
    this.ino = 1;
    this.mkdirs(cwd);
    this.mkdirs('/tmp');
    for (const [path, text] of Object.entries(files)) this.write(path, text);
  }

  clone() {
    const copy = new MemoryFS({}, this.cwd);
    copy.nodes = new Map([...this.nodes].map(([p, n]) => [p, { ...n, data: n.data?.slice() }]));
    copy.ino = this.ino;
    return copy;
  }

  resolve(path) {
    const parts = [];
    for (const part of (path.startsWith('/') ? path : `${this.cwd}/${path}`).split('/')) {
      if (part === '..') parts.pop();
      else if (part && part !== '.') parts.push(part);
    }
    return `/${parts.join('/')}`;
  }

  static parent(path) {
    return path.slice(0, path.lastIndexOf('/')) || '/';
  }

  mkdirs(path) {
    let at = '';
    for (const part of this.resolve(path).split('/').filter(Boolean)) {
      at += `/${part}`;
      if (!this.nodes.has(at)) this.nodes.set(at, { dir: true, at: Date.now(), ino: ++this.ino });
    }
  }

  exists(path) {
    return this.nodes.has(this.resolve(path));
  }

  read(path) {
    const node = this.nodes.get(this.resolve(path));
    return node && !node.dir ? new TextDecoder().decode(node.data) : null;
  }

  write(path, text) {
    const full = this.resolve(path);
    this.mkdirs(MemoryFS.parent(full));
    this.nodes.set(full, { data: new TextEncoder().encode(text), at: Date.now(), ino: ++this.ino });
  }

  list(path) {
    const dir = this.resolve(path);
    const prefix = dir === '/' ? '/' : `${dir}/`;
    return [...this.nodes.keys()]
      .filter((p) => p !== '/' && p.startsWith(prefix) && !p.slice(prefix.length).includes('/'))
      .map((p) => p.slice(prefix.length))
      .sort();
  }

  // node returns what Go's runtime wants as globalThis.fs. output(fd, bytes)
  // receives what the program prints.
  node(output) {
    const open = new Map();
    let next = 10;
    const stat = (path) => {
      const node = this.nodes.get(path);
      if (!node) throw failure('ENOENT', path);
      return {
        dev: 1, ino: node.ino, mode: node.dir ? DIR | 0o755 : FILE | 0o644, nlink: 1, uid: 1000, gid: 1000, rdev: 0,
        size: node.data?.length ?? 0, blksize: 4096, blocks: 1, atimeMs: node.at, mtimeMs: node.at, ctimeMs: node.at,
        isDirectory: () => Boolean(node.dir),
      };
    };
    const node = (path) => {
      const found = this.nodes.get(this.resolve(path));
      if (!found) throw failure('ENOENT', path);
      return found;
    };
    const handle = (fd) => {
      const h = open.get(fd);
      if (!h) throw failure('EBADF', String(fd));
      return h;
    };
    const resize = (target, size) => {
      const data = new Uint8Array(size);
      data.set(target.data.subarray(0, size));
      target.data = data;
    };
    const calls = {
      open: (path, flags) => {
        const full = this.resolve(path);
        let found = this.nodes.get(full);
        if (found && flags & constants.O_CREAT && flags & constants.O_EXCL) throw failure('EEXIST', path);
        if (!found) {
          if (!(flags & constants.O_CREAT) || !this.nodes.get(MemoryFS.parent(full))?.dir) throw failure('ENOENT', path);
          found = { data: new Uint8Array(0), at: Date.now(), ino: ++this.ino };
          this.nodes.set(full, found);
        }
        if (!found.dir && flags & constants.O_TRUNC) found.data = new Uint8Array(0);
        open.set(++next, { path: full, node: found, at: 0, append: Boolean(flags & constants.O_APPEND) });
        return next;
      },
      close: (fd) => { open.delete(fd); },
      read: (fd, buffer, offset, length, position) => {
        if (fd === 0) return 0;
        const h = handle(fd);
        if (h.node.dir) throw failure('EISDIR', h.path);
        const from = position ?? h.at;
        const chunk = h.node.data.subarray(from, from + length);
        buffer.set(chunk, offset);
        if (position === null || position === undefined) h.at += chunk.length;
        return chunk.length;
      },
      write: (fd, buffer, offset, length, position) => {
        const bytes = buffer.subarray(offset, offset + length);
        if (fd === 1 || fd === 2) {
          output(fd, bytes.slice());
          return length;
        }
        const h = handle(fd);
        const from = h.append ? h.node.data.length : position ?? h.at;
        if (from + length > h.node.data.length) resize(h.node, from + length);
        h.node.data.set(bytes, from);
        h.node.at = Date.now();
        if (position === null || position === undefined) h.at = from + length;
        return length;
      },
      stat: (path) => stat(this.resolve(path)),
      lstat: (path) => stat(this.resolve(path)),
      fstat: (fd) => stat(handle(fd).path),
      readdir: (path) => { node(path); return this.list(path); },
      mkdir: (path) => {
        const full = this.resolve(path);
        if (this.nodes.has(full)) throw failure('EEXIST', path);
        if (!this.nodes.get(MemoryFS.parent(full))?.dir) throw failure('ENOENT', path);
        this.nodes.set(full, { dir: true, at: Date.now(), ino: ++this.ino });
      },
      unlink: (path) => {
        if (node(path).dir) throw failure('EISDIR', path);
        this.nodes.delete(this.resolve(path));
      },
      rmdir: (path) => {
        if (!node(path).dir) throw failure('ENOTDIR', path);
        if (this.list(path).length) throw failure('ENOTEMPTY', path);
        this.nodes.delete(this.resolve(path));
      },
      rename: (from, to) => {
        const moved = node(from);
        if (moved.dir) throw failure('ENOSYS', from);
        this.nodes.delete(this.resolve(from));
        this.nodes.set(this.resolve(to), moved);
      },
      truncate: (path, size) => resize(node(path), size),
      ftruncate: (fd, size) => resize(handle(fd).node, size),
      chmod: (path) => { node(path); },
      fchmod: (fd) => { handle(fd); },
      utimes: (path) => { node(path); },
      fsync: () => {},
    };
    for (const name of ['chown', 'fchown', 'lchown', 'link', 'symlink', 'readlink']) {
      calls[name] = (path) => { throw failure('ENOSYS', String(path)); };
    }
    const api = { constants };
    for (const [name, call] of Object.entries(calls)) {
      api[name] = (...args) => {
        const done = args.pop();
        let result;
        try {
          result = call(...args);
        } catch (err) {
          done(err);
          return;
        }
        done(null, result);
      };
    }
    // The Go runtime writes the output of a crash without a callback.
    api.writeSync = (fd, buffer) => calls.write(fd, buffer, 0, buffer.length, null);
    return api;
  }
}

// runtime sets the globals that a Go program for js/wasm finds in Node.
export function runtime(files, output) {
  globalThis.fs = files.node(output);
  globalThis.path = { resolve: (...parts) => files.resolve(parts.join('/')) };
  globalThis.process = {
    pid: 1, ppid: 1, getuid: () => 1000, getgid: () => 1000, geteuid: () => 1000, getegid: () => 1000,
    getgroups: () => [1000], umask: () => 0o022, cwd: () => files.cwd, chdir: () => {},
  };
}
