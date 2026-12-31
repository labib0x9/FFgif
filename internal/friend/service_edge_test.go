package friend_test

// Edge-case tests for the friend service. See tests/EDGE_CASE_TESTS.md.
//
// The service had no tests. memRepo copies the SQL semantics of
// internal/infra/postgres/friend_repo.go (who may update or delete, FK and
// UNIQUE errors), so these tests show how the service behaves on top of the
// real repository's rules.

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/labib0x9/ffgif/internal/friend"

	"github.com/google/uuid"
	"github.com/lib/pq"
)

type memRepo struct {
	mu      sync.Mutex
	users   map[string]bool
	rows    map[string]friend.Friendship
	failErr error
	// gate lets a test hold every Create until all callers passed Exists.
	gate chan struct{}
}

func newMemRepo(users ...string) *memRepo {
	r := &memRepo{users: map[string]bool{}, rows: map[string]friend.Friendship{}}
	for _, u := range users {
		r.users[u] = true
	}
	return r
}

func (r *memRepo) Create(_ context.Context, a, b string) (friend.Friendship, error) {
	if r.gate != nil {
		<-r.gate
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.users[a] || !r.users[b] {
		return friend.Friendship{}, &pq.Error{Code: "23503", Constraint: "friendships_addressee_id_fkey"}
	}
	for _, f := range r.rows {
		// friendships_pair_key: UNIQUE(LEAST(a,b), GREATEST(a,b)), migration 000016
		if (f.RequesterID == a && f.AddresseeID == b) || (f.RequesterID == b && f.AddresseeID == a) {
			return friend.Friendship{}, &pq.Error{Code: "23505", Constraint: "friendships_pair_key"}
		}
	}
	f := friend.Friendship{ID: uuid.NewString(), RequesterID: a, AddresseeID: b, Status: friend.StatusPending, CreatedAt: time.Now()}
	r.rows[f.ID] = f
	return f, nil
}

func (r *memRepo) Exists(_ context.Context, a, b string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.failErr != nil {
		return false, r.failErr
	}
	for _, f := range r.rows {
		if (f.RequesterID == a && f.AddresseeID == b) || (f.RequesterID == b && f.AddresseeID == a) {
			return true, nil
		}
	}
	return false, nil
}

func (r *memRepo) UpdateStatus(_ context.Context, id, status, acting string) (friend.Friendship, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	f, ok := r.rows[id]
	if !ok || f.AddresseeID != acting || f.Status != friend.StatusPending { // WHERE id = $2 AND addressee_id = $3 AND status = 'pending'
		return friend.Friendship{}, sql.ErrNoRows
	}
	f.Status = status
	r.rows[id] = f
	return f, nil
}

func (r *memRepo) Delete(_ context.Context, id, acting string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if f, ok := r.rows[id]; ok && (f.RequesterID == acting || f.AddresseeID == acting) {
		delete(r.rows, id)
		return nil
	}
	return sql.ErrNoRows // no row affected
}

func (r *memRepo) ListFriends(context.Context, string) ([]friend.FriendResponse, error) {
	return []friend.FriendResponse{}, nil
}

func (r *memRepo) ListPendingIncoming(context.Context, string) ([]friend.FriendResponse, error) {
	return []friend.FriendResponse{}, nil
}

func (r *memRepo) GetByID(_ context.Context, id string) (friend.Friendship, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	f, ok := r.rows[id]
	if !ok {
		return friend.Friendship{}, sql.ErrNoRows
	}
	return f, nil
}

func (r *memRepo) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.rows)
}

func (r *memRepo) seed(a, b, status string) string {
	f, _ := r.Create(context.Background(), a, b)
	r.mu.Lock()
	f.Status = status
	r.rows[f.ID] = f
	r.mu.Unlock()
	return f.ID
}

var (
	alice = uuid.NewString()
	bob   = uuid.NewString()
	carol = uuid.NewString()
)

// ===========================================================================
// SendRequest
// ===========================================================================

func TestEdge_SendRequest_HappyPathCreatesAPendingRequest(t *testing.T) {
	repo := newMemRepo(alice, bob)
	f, err := friend.NewService(repo).SendRequest(context.Background(), alice, bob)
	if err != nil {
		t.Fatalf("SendRequest: %v", err)
	}
	if f.Status != friend.StatusPending || f.RequesterID != alice || f.AddresseeID != bob {
		t.Errorf("got %+v", f)
	}
}

func TestEdge_SendRequest_ToYourselfIsRejected(t *testing.T) {
	repo := newMemRepo(alice)
	_, err := friend.NewService(repo).SendRequest(context.Background(), alice, alice)
	if !errors.Is(err, friend.ErrCannotFriendSelf) {
		t.Errorf("err = %v, want ErrCannotFriendSelf", err)
	}
}

func TestEdge_SendRequest_ReverseDirectionOfAnExistingPairIsAlreadyExists(t *testing.T) {
	repo := newMemRepo(alice, bob)
	repo.seed(alice, bob, friend.StatusPending)
	_, err := friend.NewService(repo).SendRequest(context.Background(), bob, alice)
	if !errors.Is(err, friend.ErrAlreadyExists) {
		t.Errorf("err = %v, want ErrAlreadyExists", err)
	}
}

// The addressee does not exist: the FK violation must surface as NotFound,
// not as an opaque error (500).
func TestEdge_SendRequest_UnknownAddresseeIsNotFound(t *testing.T) {
	repo := newMemRepo(alice)
	_, err := friend.NewService(repo).SendRequest(context.Background(), alice, uuid.NewString())
	if !errors.Is(err, friend.ErrNotFound) {
		t.Errorf("err = %v, want ErrNotFound for a user that does not exist", err)
	}
}

// Two identical requests race past Exists; the loser hits UNIQUE and must get
// ErrAlreadyExists (409), not a 500.
func TestEdge_SendRequest_DuplicateRaceIsAlreadyExists(t *testing.T) {
	repo := newMemRepo(alice, bob)
	repo.gate = make(chan struct{})
	svc := friend.NewService(repo)

	errs := make(chan error, 2)
	for range 2 {
		go func() { _, err := svc.SendRequest(context.Background(), alice, bob); errs <- err }()
	}
	time.Sleep(50 * time.Millisecond) // both callers are now past Exists
	close(repo.gate)
	e1, e2 := <-errs, <-errs
	loser := e1
	if e1 == nil {
		loser = e2
	}
	if !errors.Is(loser, friend.ErrAlreadyExists) {
		t.Errorf("losing request err = %v, want ErrAlreadyExists", loser)
	}
}

// A->B and B->A at the same time both pass Exists, and UNIQUE only covers
// (requester, addressee), so two rows describe one relationship.
func TestEdge_SendRequest_CrossedRequestsCreateOnlyOneFriendship(t *testing.T) {
	repo := newMemRepo(alice, bob)
	repo.gate = make(chan struct{})
	svc := friend.NewService(repo)

	done := make(chan struct{}, 2)
	go func() { _, _ = svc.SendRequest(context.Background(), alice, bob); done <- struct{}{} }()
	go func() { _, _ = svc.SendRequest(context.Background(), bob, alice); done <- struct{}{} }()
	time.Sleep(50 * time.Millisecond)
	close(repo.gate)
	<-done
	<-done
	if n := repo.count(); n != 1 {
		t.Errorf("%d friendship rows for one pair of users", n)
	}
}

func TestEdge_SendRequest_BackendErrorPropagates(t *testing.T) {
	repo := newMemRepo(alice, bob)
	repo.failErr = errors.New("pq: timeout")
	if _, err := friend.NewService(repo).SendRequest(context.Background(), alice, bob); err == nil {
		t.Error("error swallowed")
	}
}

// ===========================================================================
// Accept
// ===========================================================================

func TestEdge_Accept_AddresseeAccepts(t *testing.T) {
	repo := newMemRepo(alice, bob)
	id := repo.seed(alice, bob, friend.StatusPending)
	f, err := friend.NewService(repo).Accept(context.Background(), id, bob)
	if err != nil || f.Status != friend.StatusAccepted {
		t.Errorf("Accept = %+v, %v", f, err)
	}
}

func TestEdge_Accept_RequesterCannotAcceptTheirOwnRequest(t *testing.T) {
	repo := newMemRepo(alice, bob)
	id := repo.seed(alice, bob, friend.StatusPending)
	_, err := friend.NewService(repo).Accept(context.Background(), id, alice)
	if err == nil {
		t.Error("requester accepted their own request")
	}
}

func TestEdge_Accept_StrangerCannotAccept(t *testing.T) {
	repo := newMemRepo(alice, bob, carol)
	id := repo.seed(alice, bob, friend.StatusPending)
	if _, err := friend.NewService(repo).Accept(context.Background(), id, carol); err == nil {
		t.Error("a third user accepted someone else's request")
	}
}

// Accept only makes sense on a pending request. Re-accepting is harmless, but
// accepting a "blocked" row silently unblocks it.
func TestEdge_Accept_BlockedRequestCannotBeAccepted(t *testing.T) {
	repo := newMemRepo(alice, bob)
	id := repo.seed(alice, bob, friend.StatusBlocked)
	f, err := friend.NewService(repo).Accept(context.Background(), id, bob)
	if err == nil {
		t.Errorf("a blocked relationship was turned into %q", f.Status)
	}
}

func TestEdge_Accept_AlreadyAcceptedIsNotAPendingRequest(t *testing.T) {
	repo := newMemRepo(alice, bob)
	id := repo.seed(alice, bob, friend.StatusAccepted)
	if _, err := friend.NewService(repo).Accept(context.Background(), id, bob); !errors.Is(err, friend.ErrNotFound) {
		t.Errorf("err = %v, want ErrNotFound (there is no pending request)", err)
	}
}

func TestEdge_Accept_UnknownIdIsNotFound(t *testing.T) {
	repo := newMemRepo(alice)
	if _, err := friend.NewService(repo).Accept(context.Background(), uuid.NewString(), alice); !errors.Is(err, friend.ErrNotFound) {
		t.Errorf("err = %v, want ErrNotFound", err)
	}
}

// ===========================================================================
// Reject / Remove
// ===========================================================================

// Only the addressee can reject. The repo's Delete accepts either side, so
// the requester "rejects" their own outgoing request.
func TestEdge_Reject_OnlyTheAddresseeCanReject(t *testing.T) {
	repo := newMemRepo(alice, bob)
	id := repo.seed(alice, bob, friend.StatusPending)
	err := friend.NewService(repo).Reject(context.Background(), id, alice)
	if !errors.Is(err, friend.ErrNotAuthorized) {
		t.Errorf("err = %v, want ErrNotAuthorized when the requester rejects", err)
	}
	if repo.count() != 1 {
		t.Error("the request was deleted by its own sender via the reject endpoint")
	}
}

// Rejecting an accepted friendship is "unfriend", a different action.
func TestEdge_Reject_AcceptedFriendshipIsNotARequest(t *testing.T) {
	repo := newMemRepo(alice, bob)
	id := repo.seed(alice, bob, friend.StatusAccepted)
	err := friend.NewService(repo).Reject(context.Background(), id, bob)
	if !errors.Is(err, friend.ErrNotFound) {
		t.Errorf("err = %v, want ErrNotFound", err)
	}
}

// Delete ignores rows-affected, so a missing or foreign id "succeeds".
func TestEdge_Remove_UnknownIdIsNotFound(t *testing.T) {
	repo := newMemRepo(alice)
	err := friend.NewService(repo).Remove(context.Background(), uuid.NewString(), alice)
	if !errors.Is(err, friend.ErrNotFound) {
		t.Errorf("err = %v, want ErrNotFound", err)
	}
}

func TestEdge_Remove_StrangerGetsAnErrorNotSilentSuccess(t *testing.T) {
	repo := newMemRepo(alice, bob, carol)
	id := repo.seed(alice, bob, friend.StatusAccepted)
	err := friend.NewService(repo).Remove(context.Background(), id, carol)
	if err == nil {
		t.Error("a stranger's remove returned success")
	}
	if repo.count() != 1 {
		t.Error("a stranger removed someone else's friendship")
	}
}

func TestEdge_Remove_EitherFriendCanUnfriend(t *testing.T) {
	for _, who := range []string{alice, bob} {
		repo := newMemRepo(alice, bob)
		id := repo.seed(alice, bob, friend.StatusAccepted)
		if err := friend.NewService(repo).Remove(context.Background(), id, who); err != nil {
			t.Errorf("Remove by a participant: %v", err)
		}
		if repo.count() != 0 {
			t.Error("friendship still present after removal")
		}
	}
}

// ===========================================================================
// Lists
// ===========================================================================

func TestEdge_Lists_EmptyIsAnEmptySliceNotNil(t *testing.T) {
	svc := friend.NewService(newMemRepo(alice))
	f, err := svc.ListFriends(context.Background(), alice)
	if err != nil || f == nil {
		t.Errorf("ListFriends = %v, %v; want [] (JSON null breaks clients)", f, err)
	}
	p, err := svc.ListPendingIncoming(context.Background(), alice)
	if err != nil || p == nil {
		t.Errorf("ListPendingIncoming = %v, %v", p, err)
	}
}
