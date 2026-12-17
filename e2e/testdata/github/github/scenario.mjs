// Reuses the session the seed started, then signs in with GitHub as the first configured user, as
// one the app names with GitHub's login parameter, as one the scenario picks on the fake, and once
// denied; then uses and ends the session.
import { app, get, next, show, signIn } from "./browser.mjs";

await show("sync", await get(app("/admin/sync"), { method: "POST" }));
await signIn();
await show("me", await get(app("/me")));
await signIn("?as=bob");
await next({ user: "ada" });
await signIn();
await next({ error: "access_denied" });
await signIn();
await show("me", await get(app("/me")));
await show("logout", await get(app("/logout"), { method: "POST" }));
await show("me", await get(app("/me")));
