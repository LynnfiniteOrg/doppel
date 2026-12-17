// People sign up with each provider's widget. The scenario plays the browser: a token that passes,
// carrying the action the page rendered the widget with, and doppel's magic tokens that fail.
const APP = process.env.APP_URL;

async function signup(email, provider, token) {
  const res = await fetch(APP + "/signup", {
    method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ email, provider, token }),
  });
  console.log(provider, token, res.status, await res.text());
}

await signup("ada@example.com", "turnstile", "browser-token-1?action=signup&cdata=form-1");
await signup("bob@example.com", "recaptcha", "browser-token-2?action=signup");
await signup("cy@example.com", "hcaptcha", "browser-token-3");
await signup("bot1@example.com", "turnstile", "doppel-invalid");
await signup("bot2@example.com", "recaptcha", "doppel-low-score?action=signup");
await signup("bot3@example.com", "hcaptcha", "doppel-expired");
