const res = await fetch(process.env.APP_URL + "/holiday", { method: "POST" });
if (res.status !== 200) throw new Error(`holiday: ${res.status} ${await res.text()}`);
