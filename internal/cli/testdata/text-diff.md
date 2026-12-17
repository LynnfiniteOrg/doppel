**Behavior changed.**

Comparisons below use base (a) and branch (b).

## Summary

1. **[medium]** changed response: GET / (response)
2. **[medium]** changed response: GET /robots.txt (response)
3. **[medium]** 1 row in posts differs (html)

## Database

1 row differences.

### posts — 1 rows

<details>
<summary>Row changes in posts</summary>

```json
[
  {
    "table": "posts",
    "key": {
      "id": 7
    },
    "a": {
      "kind": "update",
      "columns": {
        "html": {
          "from": "\u003comitted: 2426 bytes, sha256 5f9d8df64be22cd830f8a12f1d63e2062e2e5b7bbe7e96919366d8cb0d0c289f\u003e",
          "to": "\u003comitted: 2447 bytes, sha256 638205b34e12c75b191801772ebcb5a5358b7db493362c7c469602363b8e7641\u003e"
        }
      }
    },
    "b": {
      "kind": "update",
      "columns": {
        "html": {
          "from": "\u003comitted: 2426 bytes, sha256 5f9d8df64be22cd830f8a12f1d63e2062e2e5b7bbe7e96919366d8cb0d0c289f\u003e",
          "to": "\u003comitted: 2447 bytes, sha256 639997cfd4477255b138ca7bb6c23ce9c439a5d10f50d81076ab4a3361977740\u003e"
        }
      }
    },
    "fields": [
      {
        "path": "after.html",
        "omitted": {
          "a": {
            "bytes": 2447,
            "sha256": "638205b34e12c75b191801772ebcb5a5358b7db493362c7c469602363b8e7641"
          },
          "b": {
            "bytes": 2447,
            "sha256": "639997cfd4477255b138ca7bb6c23ce9c439a5d10f50d81076ab4a3361977740"
          }
        }
      }
    ]
  }
]
```

</details>

Row id=7, field after.html, line diff:

```diff
--- a/after.html
+++ b/after.html
@@ -39,7 +39,7 @@
 <p>paragraph 37</p>
 <p>paragraph 38</p>
 <p>paragraph 39</p>
-<p class="a">new</p>
+<p class="b">new</p>
 <p>paragraph 40</p>
 <p>paragraph 41</p>
 <p>paragraph 42</p>
```

## Files

0 file differences.

## Outbound calls

0 added, 0 missing, 0 changed.

## Emails

0 added, 0 missing, 0 changed.

## SMS

0 added, 0 missing, 0 changed.

## Responses

0 added, 0 missing, 2 changed.

<details>
<summary>Changed: GET / -&gt; 200</summary>

```json
{
  "change": "changed",
  "a": {
    "headers": {},
    "method": "GET",
    "path": "/",
    "response": "\u003comitted: 2471 bytes, sha256 55c0ce6f0c3f0f5524f5a03ce5f65f1fd5ac6c403de5db178d1ddd5ade18c6c6\u003e",
    "status": 200
  },
  "b": {
    "headers": {},
    "method": "GET",
    "path": "/",
    "response": "\u003comitted: 2426 bytes, sha256 5f9d8df64be22cd830f8a12f1d63e2062e2e5b7bbe7e96919366d8cb0d0c289f\u003e",
    "status": 200
  },
  "fields": [
    {
      "path": "response",
      "omitted": {
        "a": {
          "bytes": 2471,
          "sha256": "55c0ce6f0c3f0f5524f5a03ce5f65f1fd5ac6c403de5db178d1ddd5ade18c6c6"
        },
        "b": {
          "bytes": 2426,
          "sha256": "5f9d8df64be22cd830f8a12f1d63e2062e2e5b7bbe7e96919366d8cb0d0c289f"
        }
      }
    }
  ]
}
```

</details>

Field response, line diff:

```diff
--- a/response
+++ b/response
@@ -39,7 +39,6 @@
 <p>paragraph 37</p>
 <p>paragraph 38</p>
 <p>paragraph 39</p>
-<meta property="og:title" content="Gazette">
 <p>paragraph 40</p>
 <p>paragraph 41</p>
 <p>paragraph 42</p>
```

<details>
<summary>Changed: GET /robots.txt -&gt; 200</summary>

```json
{
  "change": "changed",
  "a": {
    "headers": null,
    "method": "GET",
    "path": "/robots.txt",
    "response": "User-agent: *\nAllow: /\n",
    "status": 200
  },
  "b": {
    "headers": null,
    "method": "GET",
    "path": "/robots.txt",
    "response": "User-agent: *\nDisallow: /\n",
    "status": 200
  },
  "fields": [
    {
      "path": "response",
      "a": "User-agent: *\nAllow: /\n",
      "b": "User-agent: *\nDisallow: /\n"
    }
  ]
}
```

</details>

Field response, line diff:

```diff
--- a/response
+++ b/response
@@ -1,2 +1,2 @@
 User-agent: *
-Allow: /
+Disallow: /
```

## Blocked outbound calls

0 added, 0 missing, 0 changed.

