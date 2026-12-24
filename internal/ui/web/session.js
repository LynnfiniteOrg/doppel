// Holds this tab's launch token and sends it with every API request.
window.doppelSession = (() => {
  const KEY = "doppel-ui-token";
  const RETRY_MS = 3000;
  let token = "";
  let stream = null;
  let handlers = null;

  function takeFromLink() {
    const link = /^#token=([0-9a-f]+)$/.exec(location.hash);
    if (!link) return false;
    token = link[1];
    try { sessionStorage.setItem(KEY, token); } catch {}
    history.replaceState(null, "", location.pathname);
    return true;
  }

  function signedIn() {
    handlers.signedIn();
    connect();
  }

  function signOut() {
    token = "";
    try { sessionStorage.removeItem(KEY); } catch {}
    stream?.abort();
    handlers.signedOut();
  }

  async function request(path, opts = {}) {
    const used = token;
    const res = await fetch(path, { ...opts, headers: { ...opts.headers, "X-Doppel-Token": used } });
    // A late answer to an earlier token must not sign out the current one.
    if (res.status === 401 && used === token) signOut();
    return res;
  }

  function dispatch(frame) {
    let name = "";
    let data = "";
    for (const line of frame.split("\n")) {
      if (line.startsWith("event: ")) name = line.slice(7);
      if (line.startsWith("data: ")) data = line.slice(6);
    }
    if (name) handlers.event(name, data);
  }

  // EventSource cannot send headers, so the event stream is read with fetch.
  async function readEvents(signal) {
    const res = await request("/api/events", { signal });
    if (!res.ok) return;
    const reader = res.body.pipeThrough(new TextDecoderStream()).getReader();
    let buffered = "";
    for (;;) {
      const { done, value } = await reader.read();
      if (done) return;
      const frames = (buffered + value).split("\n\n");
      buffered = frames.pop();
      frames.forEach(dispatch);
    }
  }

  async function connect() {
    stream?.abort();
    const { signal } = (stream = new AbortController());
    while (!signal.aborted) {
      try { await readEvents(signal); } catch {}
      if (signal.aborted) return;
      handlers.disconnected();
      await new Promise((resolve) => setTimeout(resolve, RETRY_MS));
    }
  }

  function start(h) {
    handlers = h;
    // Opening a new link in a tab that already shows the page only changes the hash.
    addEventListener("hashchange", () => { if (takeFromLink()) signedIn(); });
    if (!takeFromLink()) {
      try { token = sessionStorage.getItem(KEY) || ""; } catch {}
    }
    if (token) signedIn();
    else signOut();
  }

  return { start, request, active: () => token !== "" };
})();
