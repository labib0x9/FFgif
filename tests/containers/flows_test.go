package containers_test

// End-to-end edge cases against real infrastructure. See tests/EDGE_CASE_TESTS.md.
// Tests marked "EXPECTED TO FAIL" document a bug in the current code.

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	tokenpkg "github.com/labib0x9/ffgif/internal/security/token"

	"github.com/google/uuid"
	miniogo "github.com/minio/minio-go/v7"
)

// ===========================================================================
// Schema and migrations
// ===========================================================================

// Up, down, up on a fresh database must be clean: every down migration must
// undo its up migration exactly.
func TestTC_Migrations_UpDownUpIsClean(t *testing.T) {
	e := setup(t)
	name := "migcheck_" + strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	if _, err := e.db.Exec("create database " + name); err != nil {
		t.Fatalf("create database: %v", err)
	}
	dsn := strings.Replace(e.pgDSN, "/ffgif?", "/"+name+"?", 1)

	m := func() error { return migrateUp(dsn) }
	if err := m(); err != nil {
		t.Fatalf("first up: %v", err)
	}
	mig, err := newMigrator(dsn)
	if err != nil {
		t.Fatal(err)
	}
	if err := mig.Down(); err != nil {
		t.Fatalf("down: %v", err)
	}
	_, _ = mig.Close()
	if err := m(); err != nil {
		t.Errorf("second up after down: %v", err)
	}
}

// used_bytes and total_bytes are INT (max ~2.1 GB). A quota above 2 GB, or
// usage summed past it, overflows.
// EXPECTED TO FAIL.
func TestTC_Schema_ByteCountersAreBigint(t *testing.T) {
	e := setup(t)
	for _, col := range []string{"used_bytes", "total_bytes"} {
		var typ string
		if err := e.db.Get(&typ, `select data_type from information_schema.columns
			where table_name = 'quota' and column_name = $1`, col); err != nil {
			t.Fatal(err)
		}
		if typ != "bigint" {
			t.Errorf("quota.%s is %s, want bigint", col, typ)
		}
	}
}

// Indexes the hot queries need. Share tokens are looked up by token (PK) and
// gifs by owner; jobs by id. A missing index here is a full scan per request.
func TestTC_Schema_HotLookupsAreIndexed(t *testing.T) {
	e := setup(t)
	for table, col := range map[string]string{"gifs": "user_id", "shares": "shared_with", "share_tokens": "token", "jobs": "user_id"} {
		var n int
		_ = e.db.Get(&n, `select count(*) from pg_indexes where tablename = $1 and indexdef like '%' || $2 || '%'`, table, col)
		if n == 0 {
			t.Errorf("no index on %s(%s)", table, col)
		}
	}
}

// ===========================================================================
// Signup and login
// ===========================================================================

func TestTC_Signup_HappyPathThroughEmailVerification(t *testing.T) {
	e := setup(t)
	u := e.newUser(t, "happy")
	if r := e.call(t, "GET", "/v1/users/me/profile", u.token, nil); r.code != http.StatusOK {
		t.Errorf("profile after signup/verify/login: %s", r)
	}
}

// EXPECTED TO FAIL: concurrent signups for one address race past the
// GetByEmail check; the losers hit the UNIQUE constraint and get a 500.
func TestTC_Signup_ConcurrentDuplicateEmailsGiveOneCreatedRestConflict(t *testing.T) {
	e := setup(t)
	email := uniqueEmail("race")
	var mu sync.Mutex
	codes := map[int]int{}
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			r := e.call(t, "POST", "/v1/auth/signup", "", map[string]string{
				"username": fmt.Sprintf("race%d%s", i, uuid.NewString()[:6]), "fullname": "Race User",
				"email": email, "password": defaultPassword, "confirm_password": defaultPassword,
			})
			mu.Lock()
			codes[r.code]++
			mu.Unlock()
		})
	}
	wg.Wait()
	if codes[http.StatusCreated] != 1 || codes[http.StatusConflict] != 7 {
		t.Errorf("status histogram %v, want exactly one 201 and seven 409", codes)
	}
}

// EXPECTED TO FAIL: emails are stored verbatim.
func TestTC_Signup_EmailIsCaseInsensitive(t *testing.T) {
	e := setup(t)
	base := uniqueEmail("case")
	upper := strings.ToUpper(base[:1]) + base[1:]
	body := func(em, un string) map[string]string {
		return map[string]string{"username": un, "fullname": "Case User", "email": em, "password": defaultPassword, "confirm_password": defaultPassword}
	}
	if r := e.call(t, "POST", "/v1/auth/signup", "", body(upper, "case"+uuid.NewString()[:6])); r.code != http.StatusCreated {
		t.Fatalf("first signup: %s", r)
	}
	if r := e.call(t, "POST", "/v1/auth/signup", "", body(base, "case"+uuid.NewString()[:6])); r.code != http.StatusConflict {
		t.Errorf("same address in different case: %s, want 409", r)
	}
}

// EXPECTED TO FAIL: password + pepper > 72 bytes makes bcrypt error out.
func TestTC_Signup_LongestAllowedPasswordWorksEndToEnd(t *testing.T) {
	e := setup(t)
	pw := strings.Repeat("L", 69) + "!"
	email := uniqueEmail("longpw")
	r := e.call(t, "POST", "/v1/auth/signup", "", map[string]string{
		"username": "long" + uuid.NewString()[:6], "fullname": "Long Password",
		"email": email, "password": pw, "confirm_password": pw,
	})
	if r.code != http.StatusCreated {
		t.Errorf("signup with a 70-character password: %s", r)
	}
}

// EXPECTED TO FAIL: an unverified account answers 403 "not verified" to a
// wrong password, revealing that the address is registered.
func TestTC_Login_UnverifiedWithWrongPasswordLooksLikeAnyWrongPassword(t *testing.T) {
	e := setup(t)
	email := uniqueEmail("unverified")
	e.call(t, "POST", "/v1/auth/signup", "", map[string]string{
		"username": "unv" + uuid.NewString()[:6], "fullname": "Not Verified",
		"email": email, "password": defaultPassword, "confirm_password": defaultPassword,
	})
	wrong := e.call(t, "POST", "/v1/auth/login", "", map[string]string{"email": email, "password": "Wrong!pass1"})
	ghost := e.call(t, "POST", "/v1/auth/login", "", map[string]string{"email": uniqueEmail("ghost"), "password": "Wrong!pass1"})
	if wrong.code != ghost.code {
		t.Errorf("unverified+wrong password = %d, unknown address = %d: responses differ", wrong.code, ghost.code)
	}
}

func TestTC_Verify_TokenIsSingleUse(t *testing.T) {
	e := setup(t)
	email := uniqueEmail("once")
	e.call(t, "POST", "/v1/auth/signup", "", map[string]string{
		"username": "once" + uuid.NewString()[:6], "fullname": "Once Only",
		"email": email, "password": defaultPassword, "confirm_password": defaultPassword,
	})
	tok := e.emailToken(t, email, "signup")
	if r := e.call(t, "GET", "/v1/auth/verify?token="+tok, "", nil); r.code != http.StatusOK {
		t.Fatalf("first verify: %s", r)
	}
	if r := e.call(t, "GET", "/v1/auth/verify?token="+tok, "", nil); r.code != http.StatusGone {
		t.Errorf("second use of a verification token: %s, want 410", r)
	}
}

func TestTC_Logout_TokenIsRevokedImmediately(t *testing.T) {
	e := setup(t)
	u := e.newUser(t, "logout")
	if r := e.call(t, "POST", "/v1/auth/logout", u.token, nil); r.code >= 300 {
		t.Fatalf("logout: %s", r)
	}
	if r := e.call(t, "GET", "/v1/users/me/profile", u.token, nil); r.code != http.StatusUnauthorized {
		t.Errorf("token still accepted after logout: %s", r)
	}
}

// ===========================================================================
// Password reset and change
// ===========================================================================

// EXPECTED TO FAIL: the reset token is stored hashed and looked up raw.
func TestTC_PasswordReset_FullFlow(t *testing.T) {
	e := setup(t)
	u := e.newUser(t, "reset")

	if r := e.call(t, "POST", "/v1/auth/forgot-password", "", map[string]string{"email": u.email}); r.code != http.StatusAccepted {
		t.Fatalf("forgot-password: %s", r)
	}
	tok := e.emailToken(t, u.email, "forgot-password")

	if r := e.call(t, "GET", "/v1/auth/reset?token="+tok, "", nil); r.code != http.StatusOK {
		t.Errorf("GET /v1/auth/reset with the emailed token: %s, want 200", r)
	}
	newPw := "N3w-Passw0rd!"
	r := e.call(t, "POST", "/v1/auth/reset", "", map[string]string{"token": tok, "password": newPw, "confirm_password": newPw})
	if r.code != http.StatusOK {
		t.Fatalf("POST /v1/auth/reset with the emailed token: %s, want 200", r)
	}
	if r := e.call(t, "POST", "/v1/auth/login", "", map[string]string{"email": u.email, "password": newPw}); r.code != http.StatusOK {
		t.Errorf("login with the new password: %s", r)
	}
	if r := e.call(t, "POST", "/v1/auth/login", "", map[string]string{"email": u.email, "password": u.password}); r.code != http.StatusUnauthorized {
		t.Errorf("old password still works: %s", r)
	}
	if r := e.call(t, "POST", "/v1/auth/reset", "", map[string]string{"token": tok, "password": "An0ther-pass!", "confirm_password": "An0ther-pass!"}); r.code != http.StatusGone {
		t.Errorf("reset token reused: %s, want 410", r)
	}
}

// EXPECTED TO FAIL: JWTs stay valid for 24h after a password change, so a
// stolen token survives the victim changing their password.
func TestTC_ChangePassword_RevokesExistingSessions(t *testing.T) {
	e := setup(t)
	u := e.newUser(t, "chpw")
	newPw := "Chang3d-pass!"
	r := e.call(t, "PATCH", "/v1/users/me/change-password", u.token, map[string]string{
		"current_password": u.password, "password": newPw, "confirm_password": newPw,
	})
	if r.code >= 300 {
		t.Fatalf("change-password: %s", r)
	}
	if r := e.call(t, "GET", "/v1/users/me/profile", u.token, nil); r.code != http.StatusUnauthorized {
		t.Errorf("pre-change token still accepted: %s", r)
	}
}

// ===========================================================================
// Public share links
// ===========================================================================

// EXPECTED TO FAIL: the share token is stored hashed and looked up raw.
func TestTC_ShareLink_FullFlow(t *testing.T) {
	e := setup(t)
	alice := e.newUser(t, "sharer")
	key := e.seedGif(t, alice.id, false, true)
	recipient := uniqueEmail("recipient")

	r := e.call(t, "POST", "/v1/s", alice.token, map[string]string{
		"gif_key": key, "email": recipient, "expire_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
	})
	if r.code != http.StatusCreated {
		t.Fatalf("create share link: %s", r)
	}
	tok := r.json(t)["token"].(string)
	if mailed := e.emailToken(t, recipient, "share"); mailed != tok {
		t.Errorf("emailed token %q differs from returned token %q", mailed, tok)
	}

	if r := e.call(t, "GET", "/v1/s/"+tok, "", nil); r.code != http.StatusOK {
		t.Errorf("open share link: %s, want 200", r)
	}
	if r := e.call(t, "GET", "/v1/s/"+tok+"/download", "", nil); r.code != http.StatusOK {
		t.Errorf("download via share link: %s, want 200", r)
	}
}

// The value stored in share_tokens must not open the share: whoever can read
// the table must not gain access.
func TestTC_ShareLink_StoredValueIsNotABearerToken(t *testing.T) {
	e := setup(t)
	alice := e.newUser(t, "sharer2")
	key := e.seedGif(t, alice.id, false, false)
	e.call(t, "POST", "/v1/s", alice.token, map[string]string{
		"gif_key": key, "email": uniqueEmail("r2"), "expire_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
	})
	var stored string
	if err := e.db.Get(&stored, `select token from share_tokens where gif_key = $1`, key); err != nil {
		t.Fatal(err)
	}
	if r := e.call(t, "GET", "/v1/s/"+stored, "", nil); r.code == http.StatusOK {
		t.Error("the database value of share_tokens.token opens the share")
	}
}

func TestTC_ShareLink_ExpiredOrDeletedLinksAre404(t *testing.T) {
	e := setup(t)
	alice := e.newUser(t, "expiry")
	key := e.seedGif(t, alice.id, false, false)

	raw := uuid.NewString()
	_, err := e.db.Exec(`insert into share_tokens(gif_key, token, email, expires_at) values ($1, $2, $3, now() - interval '1 minute')`,
		key, tokenpkg.GetTokenHash(raw), uniqueEmail("old"))
	if err != nil {
		t.Fatal(err)
	}
	if r := e.call(t, "GET", "/v1/s/"+raw, "", nil); r.code != http.StatusNotFound {
		t.Errorf("expired link: %s, want 404", r)
	}

	live := uuid.NewString()
	_, _ = e.db.Exec(`insert into share_tokens(gif_key, token, email, expires_at) values ($1, $2, $3, now() + interval '1 hour')`,
		key, tokenpkg.GetTokenHash(live), uniqueEmail("live"))
	if r := e.call(t, "DELETE", "/v1/gifs/me/"+key, alice.token, nil); r.code >= 300 {
		t.Fatalf("delete gif: %s", r)
	}
	if r := e.call(t, "GET", "/v1/s/"+live, "", nil); r.code != http.StatusNotFound {
		t.Errorf("link to a deleted gif: %s, want 404", r)
	}
}

func TestTC_ShareLink_NonOwnerCannotCreate(t *testing.T) {
	e := setup(t)
	alice, mallory := e.newUser(t, "owner"), e.newUser(t, "mallory")
	key := e.seedGif(t, alice.id, false, false)
	r := e.call(t, "POST", "/v1/s", mallory.token, map[string]string{
		"gif_key": key, "email": uniqueEmail("x"), "expire_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
	})
	if r.code != http.StatusForbidden {
		t.Errorf("non-owner created a share link: %s", r)
	}
}

// EXPECTED TO FAIL: an unknown recipient bubbles up as a 500.
func TestTC_UserShare_UnknownRecipientIs404(t *testing.T) {
	e := setup(t)
	alice := e.newUser(t, "ushare")
	key := e.seedGif(t, alice.id, false, false)
	r := e.call(t, "POST", "/v1/gifs/me/"+key+"/shares", alice.token, map[string]string{
		"shared_with": uniqueEmail("nobody"), "expire_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
	})
	if r.code != http.StatusNotFound {
		t.Errorf("share with an address that has no account: %s, want 404", r)
	}
}

// ===========================================================================
// Privacy and authorization (IDOR)
// ===========================================================================

// EXPECTED TO FAIL: GET /gifs/user/{id} returns every gif, private ones too.
func TestTC_Gallery_OtherUsersPrivateGifsAreHidden(t *testing.T) {
	e := setup(t)
	alice, bob := e.newUser(t, "gallery"), e.newUser(t, "viewer")
	pub := e.seedGif(t, alice.id, true, false)
	priv := e.seedGif(t, alice.id, false, false)

	r := e.call(t, "GET", "/v1/gifs/user/"+alice.id, bob.token, nil)
	if r.code != http.StatusOK {
		t.Fatalf("gallery: %s", r)
	}
	if !bytes.Contains(r.body, []byte(pub)) {
		t.Error("public gif missing from the gallery")
	}
	if bytes.Contains(r.body, []byte(priv)) {
		t.Errorf("bob can see alice's private gif %s", priv)
	}
}

// EXPECTED TO FAIL: any user's profile includes their email.
func TestTC_Profile_OtherUsersEmailIsHidden(t *testing.T) {
	e := setup(t)
	alice, bob := e.newUser(t, "pii"), e.newUser(t, "snoop")
	r := e.call(t, "GET", "/v1/users/"+alice.id+"/profile", bob.token, nil)
	if bytes.Contains(r.body, []byte(alice.email)) {
		t.Errorf("bob can read alice's email: %s", r)
	}
}

// EXPECTED TO FAIL: Stream has no ownership check.
func TestTC_Stream_CannotStreamAnotherUsersVideo(t *testing.T) {
	e := setup(t)
	alice, bob := e.newUser(t, "streamer"), e.newUser(t, "leech")
	key := e.seedConvertedVideo(t, alice.id)
	if r := e.call(t, "GET", "/v1/uploads/"+key+"/stream", alice.token, nil); r.code != http.StatusOK {
		t.Errorf("owner stream: %s", r)
	}
	if r := e.call(t, "GET", "/v1/uploads/"+key+"/stream", bob.token, nil); r.code != http.StatusForbidden && r.code != http.StatusNotFound {
		t.Errorf("bob streamed alice's video: %s", r)
	}
}

// EXPECTED TO FAIL: converted keys contain no ':' so Convert skips its check.
func TestTC_Convert_CannotConvertAnotherUsersVideo(t *testing.T) {
	e := setup(t)
	alice, bob := e.newUser(t, "victim"), e.newUser(t, "thief")
	key := e.seedConvertedVideo(t, alice.id)
	r := e.call(t, "POST", "/v1/jobs", bob.token, map[string]any{"upload_key": key, "start_time": 0, "end_time": 2, "width": 320, "fps": 10})
	if r.code != http.StatusForbidden && r.code != http.StatusNotFound {
		t.Errorf("bob queued a conversion of alice's video: %s", r)
	}
	var n int
	_ = e.db.Get(&n, `select count(*) from jobs where user_id = $1`, bob.id)
	if n != 0 {
		t.Errorf("%d job rows created for bob", n)
	}
}

func TestTC_Gifs_NonOwnerCannotReadModifyOrDelete(t *testing.T) {
	e := setup(t)
	alice, bob := e.newUser(t, "gowner"), e.newUser(t, "gintruder")
	key := e.seedGif(t, alice.id, false, true)
	for _, c := range []struct {
		method, path string
		body         any
	}{
		{"GET", "/v1/gifs/me/" + key, nil},
		{"GET", "/v1/gifs/me/" + key + "/download", nil},
		{"GET", "/v1/gifs/me/" + key + "/thumbnail", nil},
		{"PATCH", "/v1/gifs/me/" + key, map[string]any{"name": "pwned"}},
		{"DELETE", "/v1/gifs/me/" + key, nil},
		{"POST", "/v1/gifs/me/recents/" + key + "/save", nil},
	} {
		r := e.call(t, c.method, c.path, bob.token, c.body)
		if r.code != http.StatusForbidden && r.code != http.StatusNotFound {
			t.Errorf("bob %s %s: %s, want 403/404", c.method, c.path, r)
		}
	}
	var name string
	_ = e.db.Get(&name, `select name from gifs where key = $1`, key)
	if name == "pwned" {
		t.Error("bob renamed alice's gif")
	}
}

// ===========================================================================
// Quota and pagination
// ===========================================================================

// EXPECTED TO FAIL: quota is only counted when a job finishes.
func TestTC_Convert_QuotaIsEnforcedWhenJobsAreQueued(t *testing.T) {
	e := setup(t)
	alice := e.newUser(t, "quota")
	key := e.seedConvertedVideo(t, alice.id)
	if _, err := e.db.Exec(`update quota set gif_limit = 1, gif_count = 0 where user_id = $1`, alice.id); err != nil {
		t.Fatal(err)
	}
	accepted := 0
	for range 3 {
		r := e.call(t, "POST", "/v1/jobs", alice.token, map[string]any{"upload_key": key, "start_time": 0, "end_time": 2, "width": 320, "fps": 10})
		if r.code == http.StatusAccepted {
			accepted++
		}
	}
	if accepted > 1 {
		t.Errorf("%d jobs accepted with a quota of 1", accepted)
	}
}

// EXPECTED TO FAIL: "total" is the page length and limit is unbounded.
func TestTC_Pagination_TotalAndLimit(t *testing.T) {
	e := setup(t)
	alice := e.newUser(t, "pager")
	for range 25 {
		e.seedGif(t, alice.id, false, false)
	}
	r := e.call(t, "GET", "/v1/gifs/me?limit=10&page=1", alice.token, nil).json(t)
	if n := len(r["data"].([]any)); n != 10 {
		t.Errorf("page 1 has %d items, want 10", n)
	}
	if total := r["total"].(float64); total != 25 {
		t.Errorf("total = %v, want 25", total)
	}
	if last := e.call(t, "GET", "/v1/gifs/me?limit=10&page=3", alice.token, nil).json(t); len(last["data"].([]any)) != 5 {
		t.Errorf("page 3 has %d items, want 5", len(last["data"].([]any)))
	}
	if empty := e.call(t, "GET", "/v1/gifs/me?limit=10&page=99", alice.token, nil).json(t); empty["data"] == nil {
		t.Error(`page past the end returned "data": null, want []`)
	}
	if big := e.call(t, "GET", "/v1/gifs/me?limit=100000", alice.token, nil).json(t); big["limit"].(float64) > 100 {
		t.Errorf("limit echoed as %v; must be capped", big["limit"])
	}
}

// ===========================================================================
// Uploads
// ===========================================================================

// A client that declares its size gets a URL signed for exactly that
// Content-Length: a bigger body is refused by MinIO, and a declared size
// over the limit is refused by the API. (Uploads without a declared size
// are checked by the worker before processing.)
func TestTC_Upload_PresignedUrlEnforcesTheSizeCeiling(t *testing.T) {
	e := setup(t)
	alice := e.newUser(t, "upload")

	if r := e.call(t, "POST", "/v1/uploads", alice.token, map[string]any{"filename": "clip.mp4", "size": 2 * maxUploadBytes}); r.code != http.StatusRequestEntityTooLarge {
		t.Errorf("declared size over the limit: %s, want 413", r)
	}

	r := e.call(t, "POST", "/v1/uploads", alice.token, map[string]any{"filename": "clip.mp4", "size": 1024})
	if r.code != http.StatusCreated {
		t.Fatalf("request upload URL: %s", r)
	}
	url := r.json(t)["upload_url"].(string)
	big := bytes.Repeat([]byte{0}, 2*maxUploadBytes)
	req, _ := http.NewRequest(http.MethodPut, url, bytes.NewReader(big))
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("PUT: %v", err)
	}
	res.Body.Close()
	if res.StatusCode < 400 {
		t.Errorf("uploaded %d bytes through a URL signed for 1024: %d", len(big), res.StatusCode)
	}
}

// ===========================================================================
// Account deletion
// ===========================================================================

// EXPECTED TO FAIL: rows cascade, objects in MinIO are never removed.
func TestTC_DeleteAccount_RemovesStoredObjects(t *testing.T) {
	e := setup(t)
	alice := e.newUser(t, "leaver")
	key := e.seedGif(t, alice.id, false, true)

	r := e.call(t, "DELETE", "/v1/users/me", alice.token, map[string]string{"password": alice.password})
	if r.code >= 300 {
		t.Fatalf("delete account: %s", r)
	}
	var n int
	_ = e.db.Get(&n, `select count(*) from gifs where user_id = $1`, alice.id)
	if n != 0 {
		t.Errorf("%d gif rows left after account deletion", n)
	}
	if _, err := e.minio.StatObject(context.Background(), e.cfg.Minio.StorageBucket, key, miniogo.StatObjectOptions{}); err == nil {
		t.Errorf("object %s still in storage after the account was deleted", key)
	}
	if r := e.call(t, "GET", "/v1/users/me/profile", alice.token, nil); r.code != http.StatusUnauthorized && r.code != http.StatusNotFound {
		t.Errorf("deleted account's token still works: %s", r)
	}
}

// ===========================================================================
// Friends
// ===========================================================================

// EXPECTED TO FAIL: FK violation is returned as a 500.
func TestTC_Friends_RequestToUnknownUserIs404(t *testing.T) {
	e := setup(t)
	alice := e.newUser(t, "lonely")
	r := e.call(t, "POST", "/v1/friends/requests", alice.token, map[string]string{"addressee_id": uuid.NewString()})
	if r.code != http.StatusNotFound {
		t.Errorf("friend request to a user that does not exist: %s, want 404", r)
	}
}

// EXPECTED TO FAIL: crossed requests create two rows for one relationship.
func TestTC_Friends_CrossedRequestsCreateOneFriendship(t *testing.T) {
	e := setup(t)
	for i := range 5 {
		a, b := e.newUser(t, fmt.Sprintf("xa%d", i)), e.newUser(t, fmt.Sprintf("xb%d", i))
		var wg sync.WaitGroup
		wg.Go(func() { e.call(t, "POST", "/v1/friends/requests", a.token, map[string]string{"addressee_id": b.id}) })
		wg.Go(func() { e.call(t, "POST", "/v1/friends/requests", b.token, map[string]string{"addressee_id": a.id}) })
		wg.Wait()
		var n int
		_ = e.db.Get(&n, `select count(*) from friendships where (requester_id = $1 and addressee_id = $2) or (requester_id = $2 and addressee_id = $1)`, a.id, b.id)
		if n != 1 {
			t.Errorf("pair %d: %d friendship rows", i, n)
		}
	}
}

func TestTC_Friends_FullLifecycle(t *testing.T) {
	e := setup(t)
	a, b := e.newUser(t, "fa"), e.newUser(t, "fb")
	r := e.call(t, "POST", "/v1/friends/requests", a.token, map[string]string{"addressee_id": b.id})
	if r.code != http.StatusCreated {
		t.Fatalf("send: %s", r)
	}
	id := r.json(t)["id"].(string)
	if r := e.call(t, "PATCH", "/v1/friends/requests/"+id, a.token, nil); r.code < 400 {
		t.Errorf("requester accepted their own request: %s", r)
	}
	if r := e.call(t, "PATCH", "/v1/friends/requests/"+id, b.token, nil); r.code != http.StatusOK {
		t.Fatalf("accept: %s", r)
	}
	if r := e.call(t, "GET", "/v1/friends", a.token, nil); !bytes.Contains(r.body, []byte(b.id)) {
		t.Errorf("b missing from a's friends: %s", r)
	}
	if r := e.call(t, "DELETE", "/v1/friends/"+id, a.token, nil); r.code >= 300 {
		t.Errorf("unfriend: %s", r)
	}
}

// EXPECTED TO FAIL: the repo deletes for either participant and ignores
// rows-affected.
func TestTC_Friends_RejectAndRemoveAuthorization(t *testing.T) {
	e := setup(t)
	a, b, c := e.newUser(t, "ra"), e.newUser(t, "rb"), e.newUser(t, "rc")
	r := e.call(t, "POST", "/v1/friends/requests", a.token, map[string]string{"addressee_id": b.id})
	if r.code != http.StatusCreated {
		t.Fatalf("send: %s", r)
	}
	id := r.json(t)["id"].(string)

	if r := e.call(t, "DELETE", "/v1/friends/requests/"+id, c.token, nil); r.code != http.StatusForbidden && r.code != http.StatusNotFound {
		t.Errorf("stranger rejected someone else's request: %s", r)
	}
	if r := e.call(t, "DELETE", "/v1/friends/requests/"+id, a.token, nil); r.code != http.StatusForbidden {
		t.Errorf("requester 'rejected' their own request: %s, want 403", r)
	}
	if r := e.call(t, "DELETE", "/v1/friends/"+uuid.NewString(), a.token, nil); r.code != http.StatusNotFound {
		t.Errorf("remove of a friendship that does not exist: %s, want 404", r)
	}
}

// ===========================================================================
// Operations
// ===========================================================================

// EXPECTED TO FAIL: /health returns {} with 200 regardless of dependencies.
func TestTC_Health_ReportsDependencyStatus(t *testing.T) {
	e := setup(t)
	m := e.call(t, "GET", "/v1/health", "", nil).json(t)
	if m["status"] != "ok" {
		t.Errorf("health body %v, want status=ok", m)
	}
	for _, dep := range []string{"database", "cache", "queue", "storage"} {
		if _, ok := m[dep]; !ok {
			t.Errorf("health does not report %s", dep)
		}
	}
}

func TestTC_Cors_AllowedAndDisallowedOrigins(t *testing.T) {
	e := setup(t)
	for origin, want := range map[string]string{"http://localhost:3000": "http://localhost:3000", "https://evil.example": ""} {
		req, _ := http.NewRequest(http.MethodOptions, e.server.URL+"/v1/jobs", nil)
		req.Header.Set("Origin", origin)
		res, err := e.server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if got := res.Header.Get("Access-Control-Allow-Origin"); got != want {
			t.Errorf("origin %s: ACAO = %q, want %q", origin, got, want)
		}
	}
}
