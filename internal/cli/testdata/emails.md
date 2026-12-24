a and b differ in 3 places

summary
  1. [high] missing email: "Only here" to a@example.com (+1)
  2. [high] added email: "Only here" to b@example.com (+1)
  3. [medium] changed email: "Hi" to ann@example.com (+1) (subject)

emails
  changed: to ["ann@example.com","Bob \u003cbob@example.com\u003e"]: "Hi"
    subject: "Hi" -> "Hello"
  only in a: to ["a@example.com","bob@example.com"]: "Only here"
  only in b: to ["b@example.com","bob@example.com"]: "Only here"
**Behavior changed.**

Comparisons below use base (a) and branch (b).

## Summary

1. **[high]** missing email: &#34;Only here&#34; to a@example.com (+1)
2. **[high]** added email: &#34;Only here&#34; to b@example.com (+1)
3. **[medium]** changed email: &#34;Hi&#34; to ann@example.com (+1) (subject)

## Database

0 row differences.

## Files

0 file differences.

## Outbound calls

0 added, 0 missing, 0 changed.

## Emails

1 added, 1 missing, 1 changed.

<details>
<summary>Changed: to [&#34;ann@example.com&#34;,&#34;Bob \u003cbob@example.com\u003e&#34;]: &#34;Hi&#34;</summary>

```json
{
  "change": "changed",
  "a": {
    "subject": "Hi",
    "text": "x",
    "to": [
      "ann@example.com",
      "Bob \u003cbob@example.com\u003e"
    ]
  },
  "b": {
    "subject": "Hello",
    "text": "x",
    "to": [
      "ann@example.com",
      "Bob \u003cbob@example.com\u003e"
    ]
  },
  "fields": [
    {
      "path": "subject",
      "a": "Hi",
      "b": "Hello"
    }
  ]
}
```

</details>

<details>
<summary>Missing from branch: to [&#34;a@example.com&#34;,&#34;bob@example.com&#34;]: &#34;Only here&#34;</summary>

```json
{
  "change": "only_in_a",
  "a": {
    "subject": "Only here",
    "text": "x",
    "to": [
      "a@example.com",
      "bob@example.com"
    ]
  }
}
```

</details>

<details>
<summary>Added in branch: to [&#34;b@example.com&#34;,&#34;bob@example.com&#34;]: &#34;Only here&#34;</summary>

```json
{
  "change": "only_in_b",
  "b": {
    "subject": "Only here",
    "text": "x",
    "to": [
      "b@example.com",
      "bob@example.com"
    ]
  }
}
```

</details>

## SMS

0 added, 0 missing, 0 changed.

## Responses

0 added, 0 missing, 0 changed.

## Blocked outbound calls

0 added, 0 missing, 0 changed.

changed subject: to ["ann@example.com","Bob \u003cbob@example.com\u003e"]: "Hi"
missing from branch: to ["a@example.com","bob@example.com"]: "Only here"
added in branch: to ["b@example.com","bob@example.com"]: "Only here"
