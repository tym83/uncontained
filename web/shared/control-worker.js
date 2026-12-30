// kubectl for the page, and in the lab the control plane too. The message
// that starts it is {module, env}; it answers {ready}, or {failed} when the
// program ends. Then it takes {id, args, files}, which is a kubectl command,
// and {port}, which connects an agent.
import './wasm_exec.js';
import { MemoryFS, runtime } from './fs.js';

function connect(port) {
  const open = new Map();
  port.onmessage = ({ data: { id, request, cancel } }) => {
    if (cancel) {
      open.get(id)?.();
      open.delete(id);
      return;
    }
    open.set(id, globalThis.uncontainedServe(
      request,
      (status, headers) => port.postMessage({ id, head: { status, headers } }),
      (data) => port.postMessage({ id, data }, [data.buffer]),
      () => {
        port.postMessage({ id });
        // The request may end before uncontainedServe has returned.
        queueMicrotask(() => { open.get(id)?.(); open.delete(id); });
      },
    ));
  };
}

async function start({ module, env }) {
  runtime(new MemoryFS(), () => {});
  const go = new globalThis.Go();
  go.argv = ['uncontained-lab'];
  go.env = env;
  globalThis.uncontainedReady = () => globalThis.postMessage({ ready: true });
  const ended = go.run(await WebAssembly.instantiate(module, go.importObject));
  await ended;
  throw new Error('the control plane has stopped');
}

globalThis.onmessage = async ({ data }) => {
  if (data.module) {
    start(data).catch((err) => globalThis.postMessage({ failed: String(err) }));
  } else if (data.port) {
    connect(data.port);
  } else {
    const print = (text, stream) => globalThis.postMessage({ id: data.id, text, stream });
    globalThis.postMessage({ id: data.id, code: await globalThis.uncontainedKubectl(data.args, data.files, print) });
  }
};
