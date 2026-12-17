// Ask the app where its dependency is installed.
const res = await fetch(process.env.APP_URL + "/where");
console.log(res.status, await res.text());
