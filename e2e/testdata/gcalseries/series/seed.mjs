const res = await fetch(process.env.DOPPEL_APP_URL + "/setup", { method: "POST" });
if (res.status !== 200) throw new Error(`setup: ${res.status} ${await res.text()}`);
