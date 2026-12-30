// A machine: the uncontained agent, compiled for js/wasm, in a worker of its
// own. The message that starts it is {args, files, env, port}; the worker
// answers with {log} for every line the agent logs, and {exit} at the end.
// Terminating the worker is what pulling the plug is to a computer.
import './wasm_exec.js';
import { MemoryFS, runtime } from './fs.js';
import { bridge } from './bridge.js';

globalThis.onmessage = async ({ data: { module, args, files, env, port, server } }) => {
  if (port) bridge(port, server);
  let rest = '';
  const decoder = new TextDecoder();
  runtime(new MemoryFS(files, '/home/you'), (_fd, bytes) => {
    const lines = (rest + decoder.decode(bytes, { stream: true })).split('\n');
    rest = lines.pop();
    for (const log of lines) globalThis.postMessage({ log });
  });
  const go = new globalThis.Go();
  go.argv = ['uncontained-agent', ...args];
  go.env = { HOME: '/home/you', TMPDIR: '/tmp', ...env };
  let code = 0;
  go.exit = (n) => { code = n; };
  try {
    await go.run(await WebAssembly.instantiate(module, go.importObject));
  } catch (err) {
    globalThis.postMessage({ log: String(err) });
    code = 1;
  }
  globalThis.postMessage({ exit: code });
};
