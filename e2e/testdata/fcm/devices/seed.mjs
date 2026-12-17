// Three devices register before the snapshot, as the app's mobile client would after getting a
// token from the Firebase SDK. The watch's token is one doppel's fake answers QUOTA_EXCEEDED for,
// once.
const app = process.env.DOPPEL_APP_URL;
for (const [device, token] of [["phone", "phone-token-1"], ["tablet", "tablet-token-1"], ["watch", "doppel-quota-exceeded-watch"]]) {
  const res = await fetch(app + "/devices", {
    method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ device, token }),
  });
  if (res.status !== 201) throw new Error(`register ${device}: ${res.status} ${await res.text()}`);
}
