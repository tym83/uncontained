// What a page has of uncontained: a control plane to talk to, and the
// machines that this page is.

const modules = new Map();

// load compiles a program once; every worker makes its own instance.
export function load(url) {
  if (!modules.has(url)) {
    modules.set(url, (async () => {
      const response = await fetch(url);
      if (!response.ok) throw new Error(`${url}: HTTP ${response.status}`);
      return WebAssembly.compile(await response.arrayBuffer());
    })());
    modules.get(url).catch(() => modules.delete(url));
  }
  return modules.get(url);
}

const worker = (name) => new Worker(new URL(name, import.meta.url), { type: 'module' });

export class ControlPlane {
  // open starts the worker. Without a token the control plane is in it.
  static async open(program, { server, token, ca }) {
    const plane = new ControlPlane();
    plane.server = server;
    plane.inPage = !token;
    plane.calls = new Map();
    plane.last = 0;
    plane.worker = worker('control-worker.js');
    const module = await load(new URL(program, import.meta.url).href);
    await new Promise((resolve, reject) => {
      plane.worker.onmessage = ({ data }) => {
        if (data.ready) resolve();
        else if (data.failed) reject(new Error(data.failed));
        else plane.answer(data);
      };
      plane.worker.postMessage({ module, env: { UNC_SERVER: server, UNC_TOKEN: token ?? '', UNC_CA: ca ?? '' } });
    });
    return plane;
  }

  answer({ id, text, stream, code }) {
    const call = this.calls.get(id);
    if (!call) return;
    if (text !== undefined) {
      call.result[stream] += text;
      call.print(text, stream);
    } else {
      this.calls.delete(id);
      call.resolve({ ...call.result, code });
    }
  }

  // kubectl returns { code, out, err }.
  kubectl(args, files = {}, print = () => {}) {
    const id = ++this.last;
    return new Promise((resolve) => {
      this.calls.set(id, { resolve, print, result: { out: '', err: '' } });
      this.worker.postMessage({ id, args, files });
    });
  }

  // json returns an object, a list's items, or null when there is none.
  async json(...args) {
    const { code, out } = await this.kubectl(['get', ...args, '-o', 'json']);
    if (code !== 0) return null;
    const found = JSON.parse(out);
    return found.items ?? found;
  }

  port() {
    const { port1, port2 } = new MessageChannel();
    this.worker.postMessage({ port: port1 }, [port1]);
    return port2;
  }

  close() { this.worker.terminate(); }
}

// Machine is an agent in a worker of this page.
export class Machine {
  // changed(machine) is called when there is a new line in the log.
  static async start({ name, args, files = {}, plane, changed = () => {} }) {
    const machine = Object.assign(new Machine(), { name, log: [], running: true, worker: worker('agent-worker.js') });
    const module = await load(new URL('agent.wasm', import.meta.url).href);
    machine.worker.onmessage = ({ data }) => {
      if (data.log !== undefined) machine.log.push(data.log);
      else machine.running = false;
      if (machine.log.length > 200) machine.log.shift();
      changed(machine);
    };
    const port = plane?.inPage ? plane.port() : undefined;
    machine.worker.postMessage({ module, args, files, port, server: plane?.server }, port ? [port] : []);
    return machine;
  }

  close() {
    this.running = false;
    this.worker.terminate();
  }
}
