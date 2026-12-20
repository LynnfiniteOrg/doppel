import { request, type IncomingMessage } from "node:http";
import { json } from "node:stream/consumers";

// Both scenarios make sequential requests to Booking's local JSON API. Use
// Node's keep-alive agent for plain loopback HTTP. Keep fetch for other URLs.
export function bookingAPI(base: string) {
  const endpoint = new URL(base);
  const local = endpoint.protocol === "http:" && endpoint.hostname === "127.0.0.1" &&
    !endpoint.username && !endpoint.password;
  return async function call(method: string, path: string, body?: unknown, expect?: number): Promise<any> {
    const url = base + path;
    const data = body === undefined ? undefined : JSON.stringify(body);
    const headers = data === undefined ? {} : { "content-type": "application/json" };
    let status: number, payload: unknown;
    if (local) {
      const res = await new Promise<IncomingMessage>((resolve, reject) => {
        request(url, { method, headers }, resolve).on("error", reject).end(data);
      });
      status = res.statusCode ?? 0;
      payload = await json(res);
    } else {
      const res = await fetch(url, { method, headers, body: data });
      status = res.status;
      payload = await res.json();
    }
    if (expect === undefined ? status < 200 || status >= 300 : status !== expect) {
      throw new Error(`${method} ${path}: ${status} ${JSON.stringify(payload)}`);
    }
    return payload;
  };
}
