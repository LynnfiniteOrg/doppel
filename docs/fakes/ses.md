# Fake Amazon SES

| | |
|---|---|
| Config | `fakes.ses`: `real_hosts` (default `true`). `{}` enables it; see [fakes](../config.md#fakes). |
| Variables | `DOPPEL_FAKE_SES_URL` (per-run port URL for v2 and v1 APIs). |
| Real hosts | `email.<region>.amazonaws.com` over HTTPS ([real host names](../config.md#real-host-names)). `"real_hosts": false` turns it off. |
| Recordings | Service `ses`; address `doppel-fake-ses`. |
| State | `fakes/ses.json`: sent emails, `sent_headers`, counters. |
| Diff | Sent mail is `emails` (`--expect` names `to` list and `subject`); failed sends are `calls`. |

`"fakes": {"ses": {}}` fakes Amazon SES sending at `DOPPEL_FAKE_SES_URL` for v2 (`@aws-sdk/client-sesv2`) and v1 (`@aws-sdk/client-ses`).

## SDK wiring

AWS SDKs hit `https://email.<region>.amazonaws.com` automatically with any region/credentials (`AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`). For clients [routing can't reach](../config.md#what-routing-cant-reach) or `"real_hosts": false`, set `endpoint`, `AWS_ENDPOINT_URL_SESV2` (v2), or `AWS_ENDPOINT_URL_SES` (v1) to `${DOPPEL_FAKE_SES_URL}`:

```js
const ses = new SESv2Client({ endpoint: process.env.SES_ENDPOINT, region: "us-east-1" }); // ${DOPPEL_FAKE_SES_URL}
```

Requests require AWS SigV4 (`Authorization` header or presigned query, shared with [S3](s3.md)); signature/region/scope aren't checked. Unsigned calls answer `403` `MissingAuthenticationTokenException` (v2) / `MissingAuthenticationToken` (v1) as strays; `X-Amz-*` query params are dropped from `query`.

## What it implements

- **v2 (`POST /v2/email/outbound-emails`)**: JSON, `200 {"MessageId"}` + `X-Amzn-Requestid`. Accepts `FromEmailAddress`, `Destination` (`ToAddresses`, `CcAddresses`, `BccAddresses`), `ReplyToAddresses`, `EmailTags` (`[{Name, Value}]`), `ConfigurationSetName`, `ListManagementOptions` (`ContactListName`, `TopicName`), `FeedbackForwardingEmailAddress`, identity ARNs, and `Content` (one of):
  - `Simple`: `Subject` (`Data`, `Charset`), `Body` (`Text`/`Html` `Data`, `Charset`), `Headers`, `Attachments` (`FileName`, base64 `RawContent`, `ContentType`, `ContentDisposition` `INLINE`/`ATTACHMENT`, `ContentDescription`, `ContentId`, `ContentTransferEncoding` `BASE64`/`QUOTED_PRINTABLE`/`SEVEN_BIT`).
  - `Raw`: base64 `Data` MIME parsed via [SMTP fake](mail.md#smtp) (`FromEmailAddress` fills missing `From`).
  - `Template`: `TemplateName`, `TemplateArn`, or `TemplateContent` (`Subject`/`Text`/`Html`), plus JSON `TemplateData`, `Headers`, `Attachments`.
- **v1 (`POST /`, `Version=2010-12-01`)**: form-encoded, XML `<{Action}Response>` (`MessageId`, `RequestId`):
  - `SendEmail`: `Source`, `Destination.{To,Cc,Bcc}Addresses.member.N`, `ReplyToAddresses.member.N`, `Message.Subject.{Data,Charset}`, `Message.Body.{Text,Html}.{Data,Charset}`, `ReturnPath`, `Tags.member.N.{Name,Value}`, `ConfigurationSetName`, ARNs.
  - `SendRawEmail`: base64 `RawMessage.Data`, `Destinations.member.N`, `Source`, `Tags`, `ConfigurationSetName`, ARNs.
  - `SendTemplatedEmail`: `Source`, `Destination`, `ReplyToAddresses`, `Template`/`TemplateArn`, `TemplateData`, `ReturnPath`, `Tags`, `ConfigurationSetName`.
- **Who gets raw mail**: `Destination` (v2) or `Destinations` (v1) is the envelope and decides, as [on SMTP](mail.md#smtp): `bcc` includes people only named there, and `not_sent_to` lists people a header names that it leaves out. Without any destination, the `To`, `Cc` and `Bcc` headers decide.
- **Limits & fields**: max 50 recipients; v1 lists contiguous from `member.1`, and an empty v1 list is its bare name with no value (`Destination.CcAddresses=`), as the SDKs send it. Templates aren't rendered (`template: {"name", "arn", "content", "variables"}`, `subject: null`). `Message-ID` and `Date` go to `sent_headers` only.

## Errors

- **v2** (`X-Amzn-ErrorType` + `{"message"}`): `BadRequestException` (400: missing/invalid fields, unknown nested fields, bad `TemplateData`), `MessageRejected` (400: >50 recipients, bad/recipientless raw MIME, >56 MiB body / 40 MB message), `SerializationException` (400: invalid JSON), `NotFoundException` (404: other `/v2/` routes).
- **v1** (400 XML `<ErrorResponse>`): `ValidationError`, `InvalidParameterValue`, `InvalidTemplateData`, `MessageRejected`, `InvalidAction`. Exact texts are approximated in SES style.

## Diff, determinism & limits

- **Diff**: `emails` keep `from`, `to`, `cc`, `bcc`, `not_sent_to` (raw mail), `reply_to`, `subject`, `text`, `html`, `headers`, `tags` (`[{"name", "value"}]`), `template`, `attachments` (`filename`, `content_type`, `size`, `sha256`, `content_id`, `inline`), `options` (`ConfigurationSetName`, `ListManagementOptions`, `ReturnPath`, ARNs). Recordings parse raw MIME (`Content.Raw.Message`/`RawMessage.Message`) and replace `RawContent` with `Size`/`Sha256`.
- **Determinism**: `MessageId` is `0100<clock_hex_ms>-00000000-0000-4000-8000-<counter>-000000`; `RequestId` is a counter UUID; times follow `DOPPEL_CLOCK` / [`clock_step`](../config.md#a-clock-that-steps); state is `fakes/ses.json`.
- **Left out**: SNS/events, template rendering, `SendBulkEmail`/`SendBulkTemplatedEmail`, identities, sandbox rules, quotas, inbound email, `/_doppel/sent`, and SigV4 crypto/scope checks.
