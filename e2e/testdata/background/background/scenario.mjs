// Publish, then two items straight away, then wait for the publish's background work.
const call = async (method, path) => {
  const res = await fetch(process.env.APP_URL + path, { method });
  const body = await res.text();
  if (!res.ok) throw new Error(`${method} ${path}: ${res.status} ${body}`);
  return body;
};
await call("POST", "/publish");
console.log(await call("POST", "/item"));
console.log(await call("POST", "/item"));
await call("GET", "/done");
