// Reuses the session the seed started, then signs in as the first configured user, as one the app
// names with login_hint answered by form_post, as one the scenario picks on the fake, and once
// denied; refreshes, reads the session, and signs out through the provider.
import { app, get, next, onApp, show, signIn } from "./browser.mjs";

await show("revalidate", await get(app("/admin/revalidate"), { method: "POST" }));
await signIn();
await show("me", await get(app("/me")));
await show("refresh", await get(app("/refresh"), { method: "POST" }));
await show("session", await get(app("/session")));
await signIn("?hint=bob@example.com&mode=form_post");
await next({ user: "ada-1" });
await signIn();
await next({ error: "access_denied" });
await signIn();
let res = await get(app("/logout"), { method: "POST" });
if (res.status !== 302) throw new Error(`/logout: ${res.status}`);
res = await get(res.headers.get("location")); // the provider's end_session endpoint
if (res.status !== 302) throw new Error(`end_session: ${res.status} ${await res.text()}`);
await show("logged-out", await get(onApp(res.headers.get("location"))));
await show("me", await get(app("/me")));
await show("revalidate", await get(app("/admin/revalidate"), { method: "POST" }));
