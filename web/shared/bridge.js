// fetch for a worker whose control plane is another worker: requests to the
// server go over a MessagePort, all others to the network.
export function bridge(port, server) {
  const network = globalThis.fetch.bind(globalThis);
  const waiting = new Map();
  let last = 0;
  port.onmessage = ({ data: { id, head, data } }) => waiting.get(id)?.(head, data);
  globalThis.fetch = (url, options = {}) => {
    if (!String(url).startsWith(`${server}/`)) return network(url, options);
    const id = ++last;
    return new Promise((resolve, reject) => {
      let body;
      const stream = new ReadableStream({ start(c) { body = c; } });
      const abort = () => {
        waiting.delete(id);
        port.postMessage({ id, cancel: true });
        const err = new DOMException('The request was aborted.', 'AbortError');
        reject(err);
        body.error(err);
      };
      waiting.set(id, (head, data) => {
        if (head) {
          resolve(new Response(stream, head));
        } else if (data) {
          body.enqueue(data);
        } else {
          waiting.delete(id);
          options.signal?.removeEventListener('abort', abort);
          body.close();
        }
      });
      options.signal?.addEventListener('abort', abort);
      port.postMessage({ id, request: { method: options.method ?? 'GET', url: String(url), headers: [...new Headers(options.headers)], body: options.body } });
    });
  };
}
