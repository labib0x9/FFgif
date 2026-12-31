# Edge-Case Test Suite

_Added 2026-12-09 on `main` (base commit `4832e5a`). Follows up on the earlier project review (`REVIEW.md`)._

## What was done

New tests cover every layer: services, HTTP handlers and middleware, the ffmpeg temp-file code and password hashing. There is also an end-to-end suite that runs the real API against Postgres, Redis, RabbitMQ and MinIO containers started with **testcontainers-go**.

> **Update (2026-12-09):** the fixes from `reports/REVIEW.md` are in. All 133 edge-case tests now pass, and the full suite is 321 pass, 46 skip (Docker), 0 fail. The counts below describe the code as it was when the tests were written. Where an older test encoded the old behaviour (cache-based job status, raw-token lookups, a fail-closed rate limiter, the 70-character password case), it was updated to the new behaviour; one handler test's job id became a UUID.

The tests describe how the code **should** behave. When written, **many failed on purpose**; each failure was a real bug and the failure message says what went wrong. These tests were the spec for the fixes.

| | Tests | Pass | Fail | Skip |
|---|---:|---:|---:|---:|
| Service tests (`internal/{account,media,share,friend}`) | 69 | 18 | 51 | – |
| Handler tests (`internal/{account,media,share,friend}`) | 44 | 7 | 37 | – |
| Middleware tests | 12 | 3 | 9 | – |
| Infra / pkg tests (ffmpeg, password) | 8 | 2 | 6 | – |
| **Unit total** | **133** | **30** | **103** | – |
| testcontainers end-to-end (`tests/containers`) | 32 | – | – | 32 (Docker not running here) |

Passing tests are deliberate too. They lock in behaviour that is already correct (owner can convert their own video, requester cannot accept their own friend request, every media route requires auth, and so on), so a fix for one bug cannot quietly break it.

The existing suite is unchanged: 181 pass, 4 fail, 14 skip. The 4 failures were already there before this work. I confirmed this by re-running them against the original `go.mod`. They are: `TestStream_NonOwnerCannotMintAStreamUrl`, `TestVideoWorker_TransientFailureIsRetriedNotDeadLettered`, `TestEmailWorker_SmtpTimeoutIsRetriedNotDeadLettered` and `TestRepo_MinIO_PresignedUploadHasASizeCeiling`.

> **The testcontainers suite has not been run yet.** It compiles, passes `go vet`, and skips cleanly without Docker, but the Docker daemon was not running in this session. Run it once Docker is up (see below). It may need small adjustments on first run.

---

## How to run

```bash
# all unit edge cases (fast, no Docker)
go test ./internal/... -run Edge -v

# end-to-end with throwaway containers (needs Docker running)
go test ./tests/containers/... -v
# first run pulls postgres:16-alpine, redis:7-alpine,
# rabbitmq:3-management-alpine, minio/minio:RELEASE.2024-01-16T16-07-38Z

# just one area
go test ./internal/media/ -run 'Edge_Convert' -v
```

Naming: unit edge cases start with `TestEdge_`, container tests start with `TestTC_`. The name reads as the expected behaviour (for example `TestEdge_Stream_ForeignKeyIsRefused`).

---

## Files added

| File | Layer | What it covers |
|---|---|---|
| `internal/account/auth_service_edge_test.go` | service | reset-token hashing, login enumeration/timing/outage, signup races, long passwords, email normalisation, logout panic |
| `internal/media/service_edge_test.go` | service | convert IDOR, key validation, clip params, quota (fail-closed, zero limit, reservation, concurrency), job/gif consistency, upload ext, stream/download, pagination |
| `internal/share/service_edge_test.go` | service | share-link token round-trip, stored hash is not a bearer, download accounting, cancellation, expiry bound, self-share, email normalisation |
| `internal/friend/service_edge_test.go` | service | **first tests for this service**: FK/unique errors, crossed requests, accept/reject/remove authorization and state rules |
| `internal/infra/ffmpeg/edgecases_test.go` | infra | path traversal through temp paths (actually deletes planted files), temp-name collisions between jobs |
| `internal/security/password/edgecases_test.go` | pkg | bcrypt 72-byte limit with the pepper, non-ASCII, truncation |
| `internal/media/http_edge_test.go` | handler | error→status mapping, 401 vs 500, input bounds, body size, real mux routing + Auth |
| `internal/account/auth_http_edge_test.go` | handler | enumeration via status codes, password policy, cache headers, oversized tokens |
| `internal/share/http_edge_test.go` | handler | expiry mapping, email-failure semantics, unknown recipient, cache/referrer headers, storage-key exposure |
| `internal/account/user_http_edge_test.go` | handler | other users' email disclosure, malformed ids |
| `internal/friend/http_edge_test.go` | handler | **first tests for these handlers**: validation, error mapping, malformed ids, `null` vs `[]` |
| `internal/httpx/edgecases_test.go` | middleware | rate limiter outage/headers/addr, request-id injection, JWT claim validation, CORS |
| `tests/containers/env_test.go` | e2e | container startup, migrations, API wiring identical to `cmd/ffgif`, HTTP helpers, **email capture from RabbitMQ** |
| `tests/containers/flows_test.go` | e2e | 32 full-stack scenarios (below) |

### Test approach

- **Permissive mocks plus assertions on what was recorded.** The new service tests use `AnyTimes()` mocks and in-memory fakes (`memCache`, `memQuota`, `memJobs`, friend `memRepo`), then assert on what actually happened. A failure reads like *"1 conversion job(s) were queued for someone else's video"* rather than gomock's *"unexpected call"*.
- **Fakes copy the real SQL rules.** `memQuota.IncrementUsage` mirrors the conditional `UPDATE` in `quota_repo.go`. The friend `memRepo` mirrors `friend_repo.go`: only the addressee can update, either side can delete, rows-affected is ignored, and FK/UNIQUE violations return `pq` error codes. The share `tokenStore` matches on whatever was stored. This is what exposes the bugs the old strict mocks hid: the existing reset/share tests passed because the repo was mocked with `gomock.Any()`.
- **Real tokens in the e2e suite.** `env.emailToken` reads `email.queue` in the RabbitMQ container, so signup → verify → forgot-password → reset and share-link flows use the actual token the user would receive.
- **Real path traversal.** The ffmpeg test points `TMPDIR` at a sandbox, plants files outside it, and checks that they get deleted. They do.

---

## Bugs the tests pin down

### Confirmed by failing unit tests

**Broken features**
- Password reset never works: the token is stored hashed but looked up raw (`auth`: `ResetPassword{Get,Post}_LooksUpByHash…`; e2e: `TC_PasswordReset_FullFlow`).
- Public share links never work: same cause (`share`: `ShareLink_TokenReturnedByCreate{Opens,Downloads}`; e2e: `TC_ShareLink_FullFlow`).
- **New: signup returns 500 for any password over about 58 characters.** bcrypt in x/crypto rejects inputs over 72 bytes, the pepper is appended, and validation allows 70 characters. Short non-ASCII passwords hit the same limit (`Signup_LongestAllowedPasswordIsAccepted`, `Hasher_*`, `TC_Signup_LongestAllowedPassword…`).

**Authorization / privacy**
- Convert any user's video: the ownership check is skipped for keys without `:` (`Convert_CannotConvertAnotherUsersVideo`, `TC_Convert_…`).
- Stream any key (`Stream_ForeignKeyIsRefused`, `TC_Stream_…`).
- `/v1/gifs/user/{id}` returns private GIFs (`GetGifsByUserID_OnlyRequestsPublicGifs`, `TC_Gallery_…`).
- **New:** `/v1/users/{id}/profile` returns any user's email (`GetProfileByID_DoesNotLeakAnotherUsersEmail`, `TC_Profile_…`).
- **New:** the unauthenticated `/v1/s/{token}` response exposes internal storage keys that other endpoints accept (`GetByToken_DoesNotExposeInternalStorageKeys`).
- Friends: the requester can "reject" their own request, a stranger's remove returns success, and a blocked relationship can be accepted (`Reject_*`, `Remove_*`, `Accept_Blocked…`).

**Security**
- Path traversal: a crafted key deletes files outside the temp dir. This was proven on disk (`ffmpeg: *_CraftedKeyCannotDeleteFiles…`, `Convert_RejectsKeysThatAreNotPlainObjectNames`).
- **New:** concurrent jobs on the same source share temp file names and clobber each other (`Process_TempPathsAreUniquePerJob`).
- Account enumeration: unverified accounts answer 403 before the password is checked, login skips bcrypt for unknown emails (timing about 1 µs vs 60 ms), and resend/forgot answer 404/403/500 depending on account state.
- **New:** a JWT without `exp`, with a foreign `iss` or with no `sub` is accepted. A token without `exp` then makes `Logout` **panic** with a nil dereference.
- Sessions survive a password change (`TC_ChangePassword_RevokesExistingSessions`).
- Request IDs from the client are logged verbatim, which allows log injection.
- No body limit on `/v1/jobs` and `/v1/uploads` (a 5 MB body is accepted). No size ceiling on presigned PUT.

**Data consistency**
- Quota: a read error means no limit, `gif_limit = 0` means no limit, queued jobs are not reserved, 20 concurrent requests all pass with 3 slots left, over-quota at completion only logs a warning, and byte usage is always +0.
- A job is marked `done` before the GIF row exists. `UpdateStatus` errors are swallowed.
- `gif_id` reads `"queued"` right after Convert.
- **New:** if the email lookup fails during signup (anything other than "no rows"), the user is created anyway (`Signup_LookupOutageDoesNotCreateAUser`).
- **New:** login reports a database outage as "invalid credentials".
- The download counter increments even when the URL can't be generated. Downloads ignore client cancellation (`context.Background()`).
- **New:** a rejected oversized upload leaves its transcoded video and thumbnail in storage. Keys that belong to no user are fully transcoded before being rejected.
- Unique-constraint races surface as 500 instead of 409 (signup, friend requests). Crossed friend requests create two rows.

**HTTP semantics**
- Media handlers return 500 for forbidden, not-found, quota, invalid extension, queue-down and unauthenticated cases.
- Share: an invalid expiry or an unknown recipient returns 500. A committed link whose notification email failed returns 500, and the token is lost.
- Non-UUID path ids return 500 instead of 400 (jobs, users, friends).
- `limit` is unbounded and `total` is the page length. Unknown `status` filters are accepted.
- Empty friend lists serialise as `null`.
- Rate limiter: a Redis outage returns 500 for every route, `RemoteAddr` without a port returns 500, `X-RateLimit-Reset` is a millisecond timestamp, and `X-RateLimit-Limit` reports the rate instead of the capacity.
- Responses that contain a reset token or share token are cacheable.

### Covered only by the testcontainers suite (not yet run)

- Up/down/up migrations, `quota` byte columns being `BIGINT`, indexes on hot lookups.
- 8 concurrent signups for one email → exactly one 201 and seven 409.
- Email case-insensitivity at the DB level.
- Account deletion removes MinIO objects.
- `/v1/health` reports dependencies.
- Full friend lifecycle over HTTP.
- CORS for allowed and disallowed origins.
- Expired or deleted share links return 404, and non-owners cannot create share links.

---

## Choices the tests make (adjust if you disagree)

Some expectations are product or policy calls rather than clear bugs. They are listed here so they can be changed in one place:

| Expectation | Where | Note |
|---|---|---|
| Max clip length 60 s | `media` service + handler | Pick your own bound; the point is that *some* bound exists. |
| Page `limit` capped at 100 | `media` service + handler + e2e | |
| Upload extensions allow-listed (`mp4`, `mov`, `webm`, `mkv`, …; case-insensitive) | `Upload_*` | |
| Emails trimmed and lower-cased | auth, share, e2e | |
| Password minimum 8 characters | `Signup_PasswordPolicy` | NIST SP 800-63B minimum. |
| Rate limiter **fails open**, auth blocklist **fails closed** | middleware | Availability vs. revocation: different trade-offs on purpose. |
| Foreign job id → **404**; foreign gif/stream → **403 or 404** | handlers, e2e | 404 hides existence; either is accepted where it doesn't leak. |
| Over quota → **403**; queue down → **503**; bad input → **422** | handlers | |
| Share link expiry bounded (100 years is rejected) | share | Choose your maximum. |
| A committed share link whose email failed → **201** with the token | share | Same as Signup today. |
| A password change revokes existing JWTs | e2e | Needs a token-version or `password_changed_at` check. |

---

## Side effects and caveats

- **`go.mod` changed:** added `testcontainers-go` and its `postgres`, `redis`, `rabbitmq` and `minio` modules (v0.45.0). Resolving them also upgraded `golang.org/x/crypto` 0.49 → 0.58, `x/net`, `x/sys`, `x/text` and `go.yaml.in/yaml/v3`. The existing test results are identical before and after.
- **Timing test:** `TestEdge_Login_UnknownEmailCostsAsMuchAsAWrongPassword` uses bcrypt cost 10 and takes the best of 3 runs. It fails if unknown-email logins are under half the wrong-password time, which leaves a wide margin, but timing tests can still be noisy on a loaded CI machine.
- **Race tests:** the friend race tests hold every `Create` behind a gate until both callers have passed `Exists`, so they are deterministic. The e2e signup and crossed-friend races use real concurrency and can, in theory, pass by luck.
- **e2e isolation:** containers are shared across the package. Every test creates its own users with unique emails, so the order of tests does not matter.
- **Correction to the earlier review:** it said 2 existing tests fail. There are 4: the two worker-retry tests and the MinIO size-ceiling integration test fail as well.
