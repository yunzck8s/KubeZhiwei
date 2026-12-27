package service

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/jackc/pgx/v5/pgconn"
)

type patRevokeTestRepo struct {
	*memIAMRepo
	revoke func(context.Context, string, string) error
}

func (r *patRevokeTestRepo) RevokeAPIToken(ctx context.Context, id, userID string) error {
	return r.revoke(ctx, id, userID)
}

func TestPATRevocation_DatabaseWorkIsBoundedAndUncertainMarkerSurvivesRetry(t *testing.T) {
	resetAuthPerfStateForTest(t)
	rt, iam, mr := setupTestHARuntime(t)
	ctx := context.Background()
	user, err := CreateIAMUserWithActor(ctx, CreateUserInput{
		Username: "pending-pat-user", DisplayName: "Pending PAT", Password: "PendingPAT1!",
		MustChangePassword: new(bool),
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	owner, err := ResolvePrincipalCached(ctx, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	raw, token, err := CreateMyToken(ctx, owner, "pending", 30)
	if err != nil {
		t.Fatal(err)
	}
	pat, err := AuthenticateToken(ctx, raw)
	if err != nil {
		t.Fatal(err)
	}
	ticket, _, err := IssueAuthTicket(ctx, pat, "/ws/log")
	if err != nil {
		t.Fatal(err)
	}
	markerKey := store.RedisKeyAuthPAT("revoked:" + token.ID)
	lockKey := store.RedisKeyAuthPATRevokeLock(token.ID)
	repo := &patRevokeTestRepo{memIAMRepo: iam}
	repo.revoke = func(workCtx context.Context, _, _ string) error {
		deadline, ok := workCtx.Deadline()
		if remaining := time.Until(deadline); !ok || remaining <= 0 || remaining >= mr.TTL(lockKey) {
			t.Errorf("database deadline must precede lease expiry, deadline remaining=%v, lease TTL=%v", remaining, mr.TTL(lockKey))
		}
		return context.DeadlineExceeded
	}
	rt.IAM = repo
	if err := RevokeMyToken(ctx, owner, token.ID); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected ambiguous database timeout, got %v", err)
	}
	original, err := mr.Get(markerKey)
	if err != nil {
		t.Fatalf("timeout must keep the shared revocation marker: %v", err)
	}
	repo.revoke = func(context.Context, string, string) error {
		return &pgconn.PgError{Severity: "ERROR", Code: "23514", Message: "statement rejected"}
	}
	if err := RevokeMyToken(ctx, owner, token.ID); err == nil {
		t.Fatal("expected retry to report its database failure")
	}
	if marker, err := mr.Get(markerKey); err != nil || marker != original {
		t.Fatalf("retry must keep the earlier unresolved marker, got %q (%v)", marker, err)
	}
	patLocalRevokedMu.Lock()
	delete(patLocalRevoked, token.ID)
	delete(patLocalRevokedOwner, token.ID)
	patLocalRevokedMu.Unlock()
	if mr.Exists(store.RedisKeyAuthPAT(store.HashToken(raw))) {
		t.Fatal("expected authentication to exercise the cold cache path")
	}
	if _, err := AuthenticateToken(ctx, raw); AuthErrorStatus(err) != http.StatusUnauthorized {
		t.Fatalf("shared pending marker must also protect a cold authentication cache, got %v", err)
	}
	if _, err := ConsumeAuthTicket(ctx, ticket, "/ws/log"); AuthErrorStatus(err) != http.StatusUnauthorized {
		t.Fatalf("shared pending marker must also protect tickets bound to the token, got %v", err)
	}
}

func TestPATRevocation_FinalSyncFailureIsReportedAndRetriedAfterCommit(t *testing.T) {
	for _, readback := range []bool{false, true} {
		name := "successful update"
		if readback {
			name = "confirmed readback"
		}
		t.Run(name, func(t *testing.T) {
			resetAuthPerfStateForTest(t)
			rt, iam, mr := setupTestHARuntime(t)
			ctx := context.Background()
			owner := &store.Principal{User: store.UserSummary{ID: "token-owner"}}
			token := &store.APITokenRecord{UserID: owner.User.ID, TokenHash: "test-pat-hash"}
			if err := iam.CreateAPIToken(ctx, token); err != nil {
				t.Fatal(err)
			}
			markerKey := store.RedisKeyAuthPAT("revoked:" + token.ID)
			hook := &faultInjectRedisHook{
				failCmdKeyPrefix: "set " + markerKey,
				failErr:          errors.New("failed to commit Redis marker"),
			}
			rt.Redis.Client().AddHook(hook)
			rt.IAM = &patRevokeTestRepo{memIAMRepo: iam, revoke: func(ctx context.Context, id, userID string) error {
				if err := iam.RevokeAPIToken(ctx, id, userID); err != nil {
					return err
				}
				hook.active.Store(true)
				if readback {
					return store.ErrNotFound
				}
				return nil
			}}

			if err := RevokeMyToken(ctx, owner, token.ID); AuthErrorStatus(err) != http.StatusServiceUnavailable {
				t.Fatalf("expected retryable error after unconfirmed final cache sync, got %v", err)
			}
			if got, err := iam.GetAPITokenByID(ctx, token.ID); err != nil || got.RevokedAt == nil {
				t.Fatalf("database must remain revoked, got %+v (%v)", got, err)
			}
			if !mr.Exists(markerKey) {
				t.Fatal("failed final cache sync must preserve the pending marker")
			}
			hook.active.Store(false)
			if err := RevokeMyToken(ctx, owner, token.ID); err != nil {
				t.Fatalf("idempotent retry failed: %v", err)
			}
			if marker, err := mr.Get(markerKey); err != nil || marker != "1" {
				t.Fatalf("retry must commit the marker, got %q (%v)", marker, err)
			}
		})
	}
}

func TestPATRevocation_CanceledWaitReturnsBeforeInFlightRevoke(t *testing.T) {
	resetAuthPerfStateForTest(t)
	rt, iam, _ := setupTestHARuntime(t)
	ctx := context.Background()
	owner := &store.Principal{User: store.UserSummary{ID: "token-owner"}}
	token := &store.APITokenRecord{UserID: owner.User.ID, TokenHash: "test-pat-cancel-hash"}
	if err := iam.CreateAPIToken(ctx, token); err != nil {
		t.Fatal(err)
	}

	entered := make(chan struct{}, 1)
	unblock := make(chan struct{})
	rt.IAM = &patRevokeTestRepo{memIAMRepo: iam, revoke: func(ctx context.Context, id, userID string) error {
		select {
		case entered <- struct{}{}:
		default:
		}
		select {
		case <-unblock:
			return iam.RevokeAPIToken(ctx, id, userID)
		case <-ctx.Done():
			return ctx.Err()
		}
	}}

	first := make(chan error, 1)
	var stuckWaiter <-chan error
	go func() { first <- RevokeMyToken(ctx, owner, token.ID) }()
	defer func() {
		close(unblock)
		if err := <-first; err != nil {
			t.Errorf("in-flight revocation: %v", err)
		}
		if stuckWaiter != nil {
			<-stuckWaiter
		}
		patRevokeLocalMu.Lock()
		_, leaked := patRevokeTokenLocks[token.ID]
		patRevokeLocalMu.Unlock()
		if leaked {
			t.Error("local PAT lock entry survived after both callers exited")
		}
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("first revocation did not reach the repository")
	}

	waitCtx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	second := make(chan error, 1)
	go func() { second <- RevokeMyToken(waitCtx, owner, token.ID) }()
	select {
	case err := <-second:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("waiting revoke: want deadline exceeded, got %v", err)
		}
	case <-time.After(time.Second):
		// Release the active caller before waiting for the stuck caller to exit.
		t.Error("waiting revoke ignored its deadline while the lock was held")
		stuckWaiter = second
		return
	}
	select {
	case <-entered:
		t.Fatal("canceled revocation reached the repository")
	default:
	}
}
