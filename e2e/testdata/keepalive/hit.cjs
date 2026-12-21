const phase = process.env.DOPPEL_FORK ? "run" : "seed";
fetch(process.env.DOPPEL_APP_URL + "/" + phase)
  .then((r) => {
    if (!r.ok) process.exit(1);
    return r.text();
  })
  .catch((err) => {
    console.error(err);
    process.exit(1);
  });
