package auth_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/buildsense-ai/catsco-artifacts/internal/auth"
)

func TestHTTPVerifier(t *testing.T) {
	var (
		upstreamCalls      int
		lastInternalSecret string
	)
	authSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls++
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		lastInternalSecret = r.Header.Get("X-Internal-Secret")
		switch r.Header.Get("Authorization") {
		case "Bearer valid-bob":
			isFriend := r.URL.Query().Get("friend_of_owner") == "user-alice"
			_ = json.NewEncoder(w).Encode(auth.Identity{
				Authenticated: true,
				UserID:        "user-bob",
				DisplayName:   "Bob",
				IsFriend:      isFriend,
			})
		case "Bearer expired":
			w.WriteHeader(http.StatusUnauthorized)
		case "Bearer broken":
			w.WriteHeader(http.StatusInternalServerError)
		default:
			if r.Header.Get("Cookie") == "session=cookie-alice" {
				_ = json.NewEncoder(w).Encode(auth.Identity{
					Authenticated: true,
					UserID:        "user-alice",
					DisplayName:   "Alice",
				})
				return
			}
			if uid := r.URL.Query().Get("user_id"); uid != "" {
				isFriend := uid == "user-bob" && r.URL.Query().Get("friend_of_owner") == "user-alice"
				_ = json.NewEncoder(w).Encode(auth.Identity{
					Authenticated: true,
					UserID:        uid,
					IsFriend:      isFriend,
				})
				return
			}
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	t.Cleanup(authSrv.Close)

	v := auth.NewHTTPVerifier(authSrv.URL, authSrv.Client())

	t.Run("skips upstream call when no credentials provided", func(t *testing.T) {
		callsBefore := upstreamCalls
		id, err := v.Verify(context.Background(), auth.VerifyRequest{})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if id.Authenticated {
			t.Fatalf("expected unauthenticated, got %+v", id)
		}
		if upstreamCalls != callsBefore {
			t.Fatalf("expected 0 upstream calls for anonymous request, got %d", upstreamCalls-callsBefore)
		}
	})

	t.Run("verifies Bearer token and forwards friend_of_owner", func(t *testing.T) {
		id, err := v.Verify(context.Background(), auth.VerifyRequest{
			BearerToken:   "valid-bob",
			FriendOfOwner: "user-alice",
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !id.Authenticated || id.UserID != "user-bob" || id.DisplayName != "Bob" || !id.IsFriend {
			t.Fatalf("unexpected identity: %+v", id)
		}
	})

	t.Run("verifies Cookie credentials", func(t *testing.T) {
		id, err := v.Verify(context.Background(), auth.VerifyRequest{
			CookieHeader: "session=cookie-alice",
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !id.Authenticated || id.UserID != "user-alice" {
			t.Fatalf("unexpected identity: %+v", id)
		}
	})

	t.Run("treats upstream 401 as unauthenticated without error", func(t *testing.T) {
		id, err := v.Verify(context.Background(), auth.VerifyRequest{BearerToken: "expired"})
		if err != nil {
			t.Fatalf("expected nil error on 401, got %v", err)
		}
		if id.Authenticated {
			t.Fatalf("expected unauthenticated on 401, got %+v", id)
		}
	})

	t.Run("returns error on upstream 5xx", func(t *testing.T) {
		_, err := v.Verify(context.Background(), auth.VerifyRequest{BearerToken: "broken"})
		if err == nil {
			t.Fatal("expected error on upstream 500")
		}
	})

	t.Run("verifies friend-only lookup using pre-authenticated user_id", func(t *testing.T) {
		bobFriend, err := v.Verify(context.Background(), auth.VerifyRequest{
			UserID:        "user-bob",
			FriendOfOwner: "user-alice",
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !bobFriend.Authenticated || bobFriend.UserID != "user-bob" || !bobFriend.IsFriend {
			t.Fatalf("expected bob to be friend of alice, got %+v", bobFriend)
		}

		carolFriend, err := v.Verify(context.Background(), auth.VerifyRequest{
			UserID:        "user-carol",
			FriendOfOwner: "user-alice",
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if carolFriend.IsFriend {
			t.Fatalf("expected carol NOT to be friend of alice, got %+v", carolFriend)
		}
		if lastInternalSecret != "" {
			t.Fatalf("expected empty X-Internal-Secret when InternalSecret is unset, got %q", lastInternalSecret)
		}
	})

	t.Run("sends X-Internal-Secret header when InternalSecret is configured", func(t *testing.T) {
		vSecret := auth.NewHTTPVerifier(authSrv.URL, authSrv.Client())
		vSecret.InternalSecret = "top-secret-internal-key"

		id, err := vSecret.Verify(context.Background(), auth.VerifyRequest{
			UserID:        "user-bob",
			FriendOfOwner: "user-alice",
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !id.Authenticated || !id.IsFriend {
			t.Fatalf("expected authenticated friend, got %+v", id)
		}
		if lastInternalSecret != "top-secret-internal-key" {
			t.Fatalf("X-Internal-Secret = %q, want %q", lastInternalSecret, "top-secret-internal-key")
		}
	})
}

func TestDevVerifierFriendLookupByUserID(t *testing.T) {
	dev := auth.NewDevVerifier()
	dev.AddUser("alice-tok", "user-alice", "Alice")
	dev.AddUser("bob-tok", "user-bob", "Bob")
	dev.AddFriend("user-alice", "user-bob")

	friendIdent, err := dev.Verify(context.Background(), auth.VerifyRequest{
		UserID:        "user-bob",
		FriendOfOwner: "user-alice",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !friendIdent.Authenticated || !friendIdent.IsFriend {
		t.Fatalf("expected authenticated friend for user-bob, got %+v", friendIdent)
	}

	nonFriendIdent, err := dev.Verify(context.Background(), auth.VerifyRequest{
		UserID:        "user-carol",
		FriendOfOwner: "user-alice",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if nonFriendIdent.IsFriend {
		t.Fatalf("expected carol not to be friend, got %+v", nonFriendIdent)
	}
}
