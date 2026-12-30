# Postman API tests

`ffgif.postman_collection.json` tests every route of the API: 160 requests in
9 folders, run in order. Each request checks its status code, its body and its
headers. Every response is also checked for no 5xx, an `X-Request-Id`, the
security headers, a JSON content type and the response time.

| Folder | Covers |
|---|---|
| 00 Health | `/v1/health`, unknown routes |
| 01 Auth | signup, login, verify, resend, forgot / reset password, logout guard |
| 02 Users | profile (incl. ETag update, undone afterwards), public profile, quota, delete-account guards |
| 03 Friends | request → accept → list → remove, request → reject, error cases |
| 04 GIFs | listing and pagination, details, ETag rename (undone), download / thumbnail / media URLs, access control |
| 05 Uploads & jobs | presigned upload URL, upload status, stream, conversion checks, job status |
| 06 Sharing | share with a user → access → revoke; public `/v1/s/{token}` links |
| 07 Destructive (opt-in) | save a recent GIF, delete a GIF, delete an account |
| 08 Session end | change password (and back), logout |

## Run

With the API running and the database seeded (`bootstrap seed`):

```bash
./postman/run.sh
```

The script picks two random seeded users (password `Password123!`) from
Postgres, using the `PG_*` values in `.env`, and runs Newman. Results go to the
terminal and to `postman/results/junit.xml` for CI. Exit code is non-zero if
any test fails.

Options:

```bash
BASE_URL=http://localhost:8080 ./postman/run.sh          # another server
USER_A_EMAIL=a@ffgif.local USER_B_EMAIL=b@ffgif.local ./postman/run.sh
./postman/run.sh --env-var runDestructive=true          # include folder 07
```

In the Postman app: import the collection and `ffgif.local.postman_environment.json`,
fill in `userA_email` and `userB_email`, and run the collection with the Runner.

## What it needs

- Two different verified users, A and B, each with at least two saved private
  GIFs. The seeded users all qualify.
- Newman 6.1 or later (`run.sh` uses `npx newman@6`).

## What it changes

A normal run leaves the data as it found it, except:

- one new unverified user (`pm<runId>@example.com`) per run, and the
  verification / reset emails queued for it;
- one public share link on A's GIF, expiring after an hour, and its
  notification email to `shareRecipientEmail`;
- presigned upload URLs that are never used;
- the download counter of one of A's GIFs goes up.

Profile and GIF names are renamed and then restored. A's password is changed to
`tempPassword` and back. A friendship between A and B is created and removed;
any existing one between them is cleared first.

If a run stops between "Change password" and "Change password back", A's
password stays `tempPassword` (`Postman#Temp2026`). The next run's "Login user
A" then fails. Change it back, or pick other users.

With `runDestructive=true`, folder 07 also saves one of A's recent GIFs,
deletes one of A's private GIFs for good, and deletes the account in
`deleteUser_email` / `deleteUser_password` if set.

## Rate limits

The auth routes allow 10 requests a minute per IP and 5 per 15 minutes per
email. When the API answers 429 with a short `Retry-After`, the collection
waits and retries the request (up to 3 times), so a full run takes a minute or
two. A per-email 429 (waits of many minutes) fails the run with a clear message.
Each run uses A's and B's email twice, so running with the same fixed users
more than twice in 15 minutes hits it. `run.sh` picks random users to avoid
this.

## Order

Requests depend on earlier ones: "01 Auth" logs A and B in, and later folders
use the tokens and the keys saved along the way. Run the whole collection, or
start a partial run with "01 Auth". "08 Session end" must run last: it revokes
A's and B's tokens.

## Editing

Edit the collection in the Postman app and export it back here (Collection
v2.1), or edit the JSON directly. Each request's tests are wrapped in
`if (!pm.collectionVariables.get("_skipAsserts"))`, so the 429 retry can
re-run a request without recording failures. Keep that wrapper in new requests.
