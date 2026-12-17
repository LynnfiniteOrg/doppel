**Behavior as expected.**

Comparisons below use base (a) and branch (b).

## Unexpected changes

0 differences.

## Unmet expectations

0 unmet.

## Expected changes

3 differences.

<details>
<summary>database: posts id=7, column html (expected by saved:database:1)</summary>

```json
{
  "a": {
    "from": "\u003comitted: 2426 bytes, sha256 5f9d8df64be22cd830f8a12f1d63e2062e2e5b7bbe7e96919366d8cb0d0c289f\u003e",
    "to": "\u003comitted: 2447 bytes, sha256 638205b34e12c75b191801772ebcb5a5358b7db493362c7c469602363b8e7641\u003e"
  },
  "b": {
    "from": "\u003comitted: 2426 bytes, sha256 5f9d8df64be22cd830f8a12f1d63e2062e2e5b7bbe7e96919366d8cb0d0c289f\u003e",
    "to": "\u003comitted: 2447 bytes, sha256 639997cfd4477255b138ca7bb6c23ce9c439a5d10f50d81076ab4a3361977740\u003e"
  },
  "column": "html",
  "fields": [
    {
      "omitted": {
        "a": {
          "bytes": 2447,
          "sha256": "638205b34e12c75b191801772ebcb5a5358b7db493362c7c469602363b8e7641"
        },
        "b": {
          "bytes": 2447,
          "sha256": "639997cfd4477255b138ca7bb6c23ce9c439a5d10f50d81076ab4a3361977740"
        }
      },
      "path": "after.html"
    }
  ],
  "key": {
    "id": 7
  },
  "table": "posts"
}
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

<details>
<summary>responses: changed response: GET / -&gt; 200 (expected by saved:responses:2)</summary>

```json
{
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
  "change": "changed",
  "fields": [
    {
      "omitted": {
        "a": {
          "bytes": 2471,
          "sha256": "55c0ce6f0c3f0f5524f5a03ce5f65f1fd5ac6c403de5db178d1ddd5ade18c6c6"
        },
        "b": {
          "bytes": 2426,
          "sha256": "5f9d8df64be22cd830f8a12f1d63e2062e2e5b7bbe7e96919366d8cb0d0c289f"
        }
      },
      "path": "response"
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
<summary>responses: changed response: GET /robots.txt -&gt; 200 (expected by saved:responses:3)</summary>

```json
{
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
  "change": "changed",
  "fields": [
    {
      "a": "User-agent: *\nAllow: /\n",
      "b": "User-agent: *\nDisallow: /\n",
      "path": "response"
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

