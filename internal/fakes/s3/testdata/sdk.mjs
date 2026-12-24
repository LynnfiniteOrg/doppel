// Drives every operation doppel's fake S3 supports through the official AWS SDK, unmodified, at
// S3_ENDPOINT: signed requests, checksummed and streamed (aws-chunked) uploads, and the SDK's error
// types. It leaves the bucket sdk-test holding the objects listed at the end, and exits non-zero
// when anything differs from what S3 would do.
import { strict as assert } from "node:assert";
import { createHash } from "node:crypto";
import { Readable } from "node:stream";
import { gunzipSync, gzipSync } from "node:zlib";
import {
  AbortMultipartUploadCommand, CompleteMultipartUploadCommand, CreateBucketCommand, CreateMultipartUploadCommand,
  DeleteBucketCommand, DeleteObjectCommand, GetObjectAclCommand, GetObjectCommand, GetObjectTaggingCommand, HeadBucketCommand, HeadObjectCommand,
  ListBucketsCommand, ListMultipartUploadsCommand, ListObjectsV2Command, ListPartsCommand, NoSuchBucket, NoSuchKey,
  PutObjectCommand, S3Client, S3ServiceException, UploadPartCommand,
} from "@aws-sdk/client-s3";

const s3 = new S3Client({
  endpoint: process.env.S3_ENDPOINT,
  forcePathStyle: true,
  region: "us-east-1",
  credentials: { accessKeyId: "doppel", secretAccessKey: "doppel-secret" },
});
const Bucket = "sdk-test";

async function fails(promise, name, status) {
  try {
    await promise;
  } catch (err) {
    assert(err instanceof S3ServiceException, `want an S3ServiceException, got ${err}`);
    assert.equal(err.name, name);
    assert.equal(err.$metadata.httpStatusCode, status);
    return err;
  }
  assert.fail(`want ${name}`);
}

const md5 = (s) => createHash("md5").update(s).digest();

await s3.send(new CreateBucketCommand({ Bucket }));
await fails(s3.send(new CreateBucketCommand({ Bucket })), "BucketAlreadyOwnedByYou", 409);
await s3.send(new HeadBucketCommand({ Bucket }));
await fails(s3.send(new HeadBucketCommand({ Bucket: "no-such-bucket" })), "NotFound", 404);
const { Buckets } = await s3.send(new ListBucketsCommand({}));
assert(Buckets.some((b) => b.Name === Bucket));

// The SDK's default upload: a CRC32 checksum in a header.
const json = JSON.stringify({ hello: "world" });
const put = await s3.send(new PutObjectCommand({ Bucket, Key: "docs/hello.json", Body: json, ContentType: "application/json", Metadata: { source: "sdk" } }));
assert.equal(put.ETag, `"${md5(json).toString("hex")}"`);
// Each other algorithm, and Content-MD5.
for (const ChecksumAlgorithm of ["CRC32C", "SHA1", "SHA256"]) {
  await s3.send(new PutObjectCommand({ Bucket, Key: `sums/${ChecksumAlgorithm}.txt`, Body: ChecksumAlgorithm, ChecksumAlgorithm }));
}
await s3.send(new PutObjectCommand({ Bucket, Key: "sums/md5.txt", Body: "md5", ContentMD5: md5("md5").toString("base64") }));
// A stream: aws-chunked encoding with the checksum in a trailer.
const parts = ["streamed ", "upload ", "in chunks\n"];
await s3.send(new PutObjectCommand({ Bucket, Key: "docs/stream.txt", Body: Readable.from(parts.map((p) => Buffer.from(p))), ContentLength: parts.join("").length, ContentType: "text/plain" }));
// Wrong checksums are refused, as S3 refuses them.
await fails(s3.send(new PutObjectCommand({ Bucket, Key: "bad.txt", Body: "x", ChecksumCRC32: "AAAAAA==" })), "BadDigest", 400);
await fails(s3.send(new PutObjectCommand({ Bucket, Key: "bad.txt", Body: "x", ContentMD5: md5("y").toString("base64") })), "BadDigest", 400);

const got = await s3.send(new GetObjectCommand({ Bucket, Key: "docs/hello.json" }));
assert.equal(await got.Body.transformToString(), json);
assert.equal(got.ContentType, "application/json");
assert.deepEqual(got.Metadata, { source: "sdk" });
assert.equal(got.ETag, put.ETag);
const checked = await s3.send(new GetObjectCommand({ Bucket, Key: "docs/stream.txt", ChecksumMode: "ENABLED" }));
assert.equal(await checked.Body.transformToString(), parts.join(""));
const head = await s3.send(new HeadObjectCommand({ Bucket, Key: "docs/stream.txt" }));
assert.equal(head.ContentLength, parts.join("").length);
assert.equal(head.ContentType, "text/plain");

const missing = await fails(s3.send(new GetObjectCommand({ Bucket, Key: "nope" })), "NoSuchKey", 404);
assert(missing instanceof NoSuchKey);
assert(await fails(s3.send(new GetObjectCommand({ Bucket: "no-such-bucket", Key: "nope" })), "NoSuchBucket", 404) instanceof NoSuchBucket);
await fails(s3.send(new HeadObjectCommand({ Bucket, Key: "nope" })), "NotFound", 404);

// Listing: prefix, delimiter, max-keys with continuation tokens, start-after.
for (const Key of ["list/a/1", "list/a/2", "list/b/1", "list/c"]) {
  await s3.send(new PutObjectCommand({ Bucket, Key, Body: Key }));
}
const byPrefix = await s3.send(new ListObjectsV2Command({ Bucket, Prefix: "list/a/" }));
assert.deepEqual(byPrefix.Contents.map((o) => o.Key), ["list/a/1", "list/a/2"]);
assert.equal(byPrefix.KeyCount, 2);
const tree = await s3.send(new ListObjectsV2Command({ Bucket, Prefix: "list/", Delimiter: "/" }));
assert.deepEqual(tree.CommonPrefixes.map((p) => p.Prefix), ["list/a/", "list/b/"]);
assert.deepEqual(tree.Contents.map((o) => o.Key), ["list/c"]);
const pages = [];
let ContinuationToken;
do {
  const page = await s3.send(new ListObjectsV2Command({ Bucket, Prefix: "list/", Delimiter: "/", MaxKeys: 1, ContinuationToken }));
  pages.push([...(page.CommonPrefixes ?? []).map((p) => p.Prefix), ...(page.Contents ?? []).map((o) => o.Key)]);
  ContinuationToken = page.NextContinuationToken;
  assert.equal(page.IsTruncated, Boolean(ContinuationToken));
} while (ContinuationToken);
assert.deepEqual(pages, [["list/a/"], ["list/b/"], ["list/c"]]);
const after = await s3.send(new ListObjectsV2Command({ Bucket, Prefix: "list/", StartAfter: "list/a/2" }));
assert.deepEqual(after.Contents.map((o) => o.Key), ["list/b/1", "list/c"]);

await s3.send(new DeleteObjectCommand({ Bucket, Key: "list/c" }));
await fails(s3.send(new GetObjectCommand({ Bucket, Key: "list/c" })), "NoSuchKey", 404);
await fails(s3.send(new DeleteBucketCommand({ Bucket })), "BucketNotEmpty", 409);
await fails(s3.send(new GetObjectAclCommand({ Bucket, Key: "list/a/1" })), "NotImplemented", 501);

// Multipart uploads: out-of-order upload including a streamed part, paging, completion, and abort.
const created = await s3.send(new CreateMultipartUploadCommand({
  Bucket,
  Key: "docs/multipart.txt",
  ContentType: "text/plain",
  Metadata: { mode: "multipart" },
  ChecksumAlgorithm: "CRC32",
}));
const wantUploadId = `doppel-upload-${createHash("sha256").update("sdk-test/docs/multipart.txt").digest("hex").slice(0, 12)}-000001`;
assert.equal(created.UploadId, wantUploadId);

const part1Body = "first part\n";
const part2Body = "second part\n";
const up2 = await s3.send(new UploadPartCommand({
  Bucket,
  Key: "docs/multipart.txt",
  UploadId: created.UploadId,
  PartNumber: 2,
  Body: part2Body,
  ChecksumAlgorithm: "CRC32",
}));
const up1 = await s3.send(new UploadPartCommand({
  Bucket,
  Key: "docs/multipart.txt",
  UploadId: created.UploadId,
  PartNumber: 1,
  Body: Readable.from([Buffer.from("first "), Buffer.from("part\n")]),
  ContentLength: part1Body.length,
  ChecksumAlgorithm: "CRC32",
}));

const active = await s3.send(new ListMultipartUploadsCommand({ Bucket }));
assert(active.Uploads.some((u) => u.Key === "docs/multipart.txt" && u.UploadId === created.UploadId));

const listedParts = [];
let partMarker;
do {
  const page = await s3.send(new ListPartsCommand({
    Bucket,
    Key: "docs/multipart.txt",
    UploadId: created.UploadId,
    MaxParts: 1,
    PartNumberMarker: partMarker,
  }));
  listedParts.push(...(page.Parts ?? []).map((p) => p.PartNumber));
  partMarker = page.IsTruncated ? String(page.NextPartNumberMarker) : undefined;
} while (partMarker !== undefined);
assert.deepEqual(listedParts, [1, 2]);

const completed = await s3.send(new CompleteMultipartUploadCommand({
  Bucket,
  Key: "docs/multipart.txt",
  UploadId: created.UploadId,
  MultipartUpload: {
    Parts: [
      { PartNumber: 1, ETag: up1.ETag, ChecksumCRC32: up1.ChecksumCRC32 },
      { PartNumber: 2, ETag: up2.ETag, ChecksumCRC32: up2.ChecksumCRC32 },
    ],
  },
}));
const wantMpETag = `"${md5(Buffer.concat([md5(part1Body), md5(part2Body)])).toString("hex")}-2"`;
assert.equal(completed.ETag, wantMpETag);

const gotMp = await s3.send(new GetObjectCommand({ Bucket, Key: "docs/multipart.txt", ChecksumMode: "ENABLED" }));
assert.equal(await gotMp.Body.transformToString(), part1Body + part2Body);
assert.equal(gotMp.ContentType, "text/plain");
assert.deepEqual(gotMp.Metadata, { mode: "multipart" });
assert.equal(gotMp.ETag, wantMpETag);
assert(gotMp.ChecksumCRC32 && gotMp.ChecksumCRC32.endsWith("-2"));

const headMp = await s3.send(new HeadObjectCommand({ Bucket, Key: "docs/multipart.txt" }));
assert.equal(headMp.ETag, wantMpETag);
assert.equal(headMp.ContentLength, part1Body.length + part2Body.length);

const toAbort = await s3.send(new CreateMultipartUploadCommand({ Bucket, Key: "docs/aborted.txt" }));
await s3.send(new UploadPartCommand({ Bucket, Key: "docs/aborted.txt", UploadId: toAbort.UploadId, PartNumber: 1, Body: "temp" }));
await s3.send(new AbortMultipartUploadCommand({ Bucket, Key: "docs/aborted.txt", UploadId: toAbort.UploadId }));
await fails(s3.send(new ListPartsCommand({ Bucket, Key: "docs/aborted.txt", UploadId: toAbort.UploadId })), "NoSuchUpload", 404);

// Upload settings come back on GET and HEAD, from both kinds of upload. A gzipped file can be read
// again because its Content-Encoding is kept, also when the upload itself was aws-chunked.
const settings = {
  CacheControl: "private, max-age=60", ContentDisposition: 'attachment; filename="report.csv"', ContentEncoding: "gzip",
  ContentLanguage: "de", StorageClass: "STANDARD_IA", WebsiteRedirectLocation: "/new", ServerSideEncryption: "aws:kms",
  SSEKMSKeyId: "alias/reports", BucketKeyEnabled: true, ObjectLockMode: "GOVERNANCE",
  ObjectLockRetainUntilDate: new Date("2033-01-01T00:00:00Z"), ObjectLockLegalHoldStatus: "ON",
};
const uploadOnly = { Expires: new Date("2033-12-01T16:00:00Z"), Tagging: "team=billing&kind=a%20b" };
const report = "id,amount\n1,4500\n";
const zipped = gzipSync(report);
const Key = "settings/report.csv";
const uploads = {
  "in one piece": () => s3.send(new PutObjectCommand({ Bucket, Key, Body: zipped, ...settings, ...uploadOnly })),
  streamed: () => s3.send(new PutObjectCommand({ Bucket, Key, Body: Readable.from([zipped]), ContentLength: zipped.length, ...settings, ...uploadOnly })),
  "in parts": async () => {
    const { UploadId } = await s3.send(new CreateMultipartUploadCommand({ Bucket, Key, ...settings, ...uploadOnly }));
    const { ETag } = await s3.send(new UploadPartCommand({ Bucket, Key, UploadId, PartNumber: 1, Body: zipped }));
    return s3.send(new CompleteMultipartUploadCommand({ Bucket, Key, UploadId, MultipartUpload: { Parts: [{ PartNumber: 1, ETag }] } }));
  },
};
for (const [how, upload] of Object.entries(uploads)) {
  const done = await upload();
  assert.equal(done.ServerSideEncryption, "aws:kms", how);
  const got = await s3.send(new GetObjectCommand({ Bucket, Key }));
  const stored = Buffer.from(await got.Body.transformToByteArray());
  assert.equal((got.ContentEncoding === "gzip" ? gunzipSync(stored) : stored).toString(), report, how);
  for (const answer of [got, await s3.send(new HeadObjectCommand({ Bucket, Key }))]) {
    for (const [name, value] of Object.entries(settings)) assert.deepEqual(answer[name], value, `${name}, ${how}`);
    assert.equal(answer.ExpiresString, "Thu, 01 Dec 2033 16:00:00 GMT", how);
  }
  assert.equal(got.TagCount, 2, how);
  const { TagSet } = await s3.send(new GetObjectTaggingCommand({ Bucket, Key }));
  assert.deepEqual(TagSet, [{ Key: "kind", Value: "a b" }, { Key: "team", Value: "billing" }], how);
}
const inline = await s3.send(new GetObjectCommand({ Bucket, Key, ResponseContentDisposition: "inline" }));
assert.equal(inline.ContentDisposition, "inline");
assert.equal(inline.CacheControl, settings.CacheControl);
await inline.Body.transformToByteArray();
const [listed] = (await s3.send(new ListObjectsV2Command({ Bucket, Prefix: Key }))).Contents;
assert.equal(listed.StorageClass, "STANDARD_IA");
await s3.send(new DeleteObjectCommand({ Bucket, Key }));
const plain = await s3.send(new HeadObjectCommand({ Bucket, Key: "docs/hello.json" }));
assert.equal(plain.ServerSideEncryption, "AES256");
assert.equal(plain.StorageClass, undefined);
assert.deepEqual((await s3.send(new GetObjectTaggingCommand({ Bucket, Key: "docs/hello.json" }))).TagSet, []);
await fails(s3.send(new PutObjectCommand({ Bucket, Key, Body: "x", StorageClass: "CHEAP" })), "InvalidStorageClass", 400);

const { Contents } = await s3.send(new ListObjectsV2Command({ Bucket }));
console.log(JSON.stringify({ ok: true, keys: Contents.map((o) => o.Key) }));
