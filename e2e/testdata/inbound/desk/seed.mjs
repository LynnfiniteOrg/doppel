// The seed opens a ticket, which emails its requester through the mail provider.
const res = await fetch(`${process.env.DOPPEL_APP_URL}/tickets`, {
  method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ email: "ada@example.com", subject: "Booking for Tuesday" }),
});
console.log(res.status, await res.text());
if (!res.ok) process.exit(1);
