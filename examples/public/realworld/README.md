# RealWorld Express under doppel

[node-express-realworld-example-app](https://github.com/gothinkster/node-express-realworld-example-app)
at commit `30b68e1` (Express, Prisma 4, Postgres), unchanged. Use Node.js 22 as in CI.
The pinned app's `buffer-equal-constant-time` dependency fails at startup on Node.js 26.

```sh
git clone https://github.com/gothinkster/node-express-realworld-example-app realworld
cd realworld && git checkout 30b68e1e881462b2f4164ea09ab4c4f5699c7b0b
npm ci && npx prisma generate && npx nx build api
cp /path/to/doppel/examples/public/realworld/* .
doppel snapshot && doppel fork base a && doppel fork base b
doppel run a && doppel run b
doppel diff a b
```

At `30b68e1`, the [upstream seed](https://github.com/gothinkster/node-express-realworld-example-app/blob/30b68e1e881462b2f4164ea09ab4c4f5699c7b0b/src/prisma/seed.ts#L40-L55)
creates 12 articles per writer concurrently. Two articles can try to create the same tag,
and the seed logs Prisma `P2002` on `Tag.name` but exits successfully with partial data.

Setup runs only migrations. `doppel-seed.mjs` sends API requests one at a time and
numbers titles to keep slugs unique even when random words repeat. The snapshot
should contain 40 demo writers, 200 articles and 400 comments.

On macOS and Linux the native/kernel shims intercept Prisma's clock (`dlopen` strips `RTLD_DEEPBIND` on Linux), so the same code produces an empty diff on two forks without `--control`.
