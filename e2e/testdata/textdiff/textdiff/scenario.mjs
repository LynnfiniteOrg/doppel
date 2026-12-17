// Publish an article, then read the front page and robots.txt.
const APP = process.env.APP_URL;

const res = await fetch(APP + "/articles", {
  method: "POST",
  headers: { "content-type": "application/json" },
  body: JSON.stringify({ title: "Rivers in spring" }),
});
console.log("/articles", res.status, await res.text());
for (const path of ["/", "/robots.txt"]) {
  const page = await fetch(APP + path);
  console.log(path, page.status, (await page.text()).length);
}
