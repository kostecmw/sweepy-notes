// A proxy between the browsers and the service. It records everything a browser sends, which
// no browser API shows completely, and can break the exchange.
import { createServer, request as forward } from "node:http";

/**
 * A fault gets the request and returns what happens to it, or undefined:
 *   "drop"              nothing reaches the service, the connection is closed
 *   "drop answer"       the service answers, the connection is closed
 *   "cut"               the browser gets the headers and half of the body
 *   { status, headers, body }  the answer of the proxy instead of the service
 *   { change: (body) => body } changes the body of the answer
 *   { wait: promise }          forwards after the promise
 *   { hold: promise }          forwards at once and answers after the promise
 */
export async function startProxy(name, targetPort, records, port = 0) {
  const proxy = { fault: () => undefined };
  const server = createServer((request, response) => {
    const chunks = [];
    const record = { listener: name, method: request.method, url: request.url, headers: request.rawHeaders, body: Buffer.alloc(0) };
    records.push(record);
    request.on("data", (chunk) => chunks.push(chunk));
    request.on("error", () => response.destroy());
    request.on("end", async () => {
      record.body = Buffer.concat(chunks);
      const fault = proxy.fault(record);
      if (fault === "drop") {
        request.socket.destroy();
        return;
      }
      if (fault?.status) {
        response.writeHead(fault.status, fault.headers ?? {});
        response.end(fault.body ?? "");
        return;
      }
      await fault?.wait;
      const { connection, ...sent } = request.headers;
      const upstream = forward({ host: "127.0.0.1", port: targetPort, method: request.method, path: request.url, headers: sent, agent: false }, (answer) => {
        const parts = [];
        answer.on("data", (chunk) => parts.push(chunk));
        answer.on("end", async () => {
          await fault?.hold;
          let body = Buffer.concat(parts);
          record.status = answer.statusCode;
          if (fault === "drop answer") {
            request.socket.destroy();
            return;
          }
          if (fault?.change) {
            body = fault.change(body);
          }
          const { connection, ...headers } = answer.headers;
          if (headers["content-length"] !== undefined) {
            headers["content-length"] = body.length;
          }
          response.writeHead(answer.statusCode, headers);
          if (fault === "cut") {
            response.write(body.subarray(0, body.length >> 1), () => setTimeout(() => request.socket.destroy(), 200));
            return;
          }
          response.end(body);
        });
      });
      upstream.on("error", () => request.socket.destroy());
      upstream.end(record.body);
    });
  });
  await new Promise((resolve) => server.listen(port, "127.0.0.1", resolve));
  proxy.port = server.address().port;
  proxy.close = () => {
    server.close();
    server.closeAllConnections();
  };
  return proxy;
}
