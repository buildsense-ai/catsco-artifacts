package auth

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"sync"

	"github.com/buildsense-ai/catsco-artifacts/pkg/contract"
)

// DevSessionCookieName is the default cookie name checked by DevVerifier when
// no Authorization Bearer header is supplied.
const DevSessionCookieName = "catsco_session"

// Identity is the authenticated Visitor identity resolved by an AuthVerifier.
type Identity struct {
	Authenticated bool   `json:"authenticated"`
	UserID        string `json:"user_id,omitempty"`
	DisplayName   string `json:"display_name,omitempty"`
	IsFriend      bool   `json:"is_friend,omitempty"`
}

// VerifyRequest holds the raw credentials forwarded from an incoming HTTP request.
type VerifyRequest struct {
	BearerToken   string
	CookieHeader  string
	FriendOfOwner string
	// UserID is an optional already-authenticated user ID (e.g. resolved from a
	// local PAT) used solely with FriendOfOwner to verify friendship status.
	UserID string
}

// Verifier is the external auth seam that validates platform tokens or session cookies.
type Verifier interface {
	Verify(ctx context.Context, req VerifyRequest) (Identity, error)
}

// ExtractVerifyRequest extracts Bearer token and Cookie credentials from r
// without reading any untrusted X-Catsco-* headers.
func ExtractVerifyRequest(r *http.Request, friendOfOwner string) VerifyRequest {
	var token string
	if authz := strings.TrimSpace(r.Header.Get("Authorization")); authz != "" {
		if len(authz) > 7 && strings.EqualFold(authz[:7], "Bearer ") {
			token = strings.TrimSpace(authz[7:])
		}
	}
	return VerifyRequest{
		BearerToken:   token,
		CookieHeader:  r.Header.Get("Cookie"),
		FriendOfOwner: friendOfOwner,
	}
}

type devUser struct {
	userID      string
	displayName string
}

// DevVerifier is a local development and in-process testing adapter for Verifier.
type DevVerifier struct {
	mu      sync.RWMutex
	users   map[string]devUser             // token -> user
	friends map[string]map[string]struct{} // ownerID -> set of friend userIDs
}

// NewDevVerifier constructs an empty DevVerifier.
func NewDevVerifier() *DevVerifier {
	return &DevVerifier{
		users:   make(map[string]devUser),
		friends: make(map[string]map[string]struct{}),
	}
}

// AddUser registers a Bearer/cookie token for a local user.
func (d *DevVerifier) AddUser(token, userID, displayName string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.users[token] = devUser{userID: userID, displayName: displayName}
}

// AddFriend marks friendID as a friend of ownerID.
func (d *DevVerifier) AddFriend(ownerID, friendID string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.friends[ownerID] == nil {
		d.friends[ownerID] = make(map[string]struct{})
	}
	d.friends[ownerID][friendID] = struct{}{}
}

// Accounts returns a deterministic snapshot of registered local dev accounts
// and their configured friendships for the local dev management UI.
func (d *DevVerifier) Accounts() []contract.DevAccount {
	d.mu.RLock()
	defer d.mu.RUnlock()

	accounts := make([]contract.DevAccount, 0, len(d.users))
	for tok, u := range d.users {
		var friends []string
		if set := d.friends[u.userID]; len(set) > 0 {
			friends = make([]string, 0, len(set))
			for fid := range set {
				friends = append(friends, fid)
			}
			sort.Strings(friends)
		}
		accounts = append(accounts, contract.DevAccount{
			UserID:      u.userID,
			DisplayName: u.displayName,
			Token:       tok,
			Friends:     friends,
		})
	}
	sort.Slice(accounts, func(i, j int) bool {
		if accounts[i].UserID != accounts[j].UserID {
			return accounts[i].UserID < accounts[j].UserID
		}
		return accounts[i].Token < accounts[j].Token
	})
	return accounts
}

// Verify checks BearerToken first, falling back to the catsco_session cookie.
// When no credential is supplied but both UserID and FriendOfOwner are set
// (used after local PAT verification), Verify resolves friendship status.
func (d *DevVerifier) Verify(_ context.Context, req VerifyRequest) (Identity, error) {
	token := strings.TrimSpace(req.BearerToken)
	if token == "" && req.CookieHeader != "" {
		token = parseCookieValue(req.CookieHeader, DevSessionCookieName)
	}
	if token == "" {
		uid := strings.TrimSpace(req.UserID)
		owner := strings.TrimSpace(req.FriendOfOwner)
		if uid == "" || owner == "" {
			return Identity{Authenticated: false}, nil
		}
		d.mu.RLock()
		isFriend := uid == owner
		if !isFriend {
			if set, exists := d.friends[owner]; exists {
				_, isFriend = set[uid]
			}
		}
		d.mu.RUnlock()
		return Identity{
			Authenticated: true,
			UserID:        uid,
			IsFriend:      isFriend,
		}, nil
	}

	d.mu.RLock()
	u, ok := d.users[token]
	var isFriend bool
	if ok && req.FriendOfOwner != "" {
		if req.FriendOfOwner == u.userID {
			isFriend = true
		} else if set, exists := d.friends[req.FriendOfOwner]; exists {
			_, isFriend = set[u.userID]
		}
	}
	d.mu.RUnlock()

	if !ok {
		return Identity{Authenticated: false}, nil
	}
	return Identity{
		Authenticated: true,
		UserID:        u.userID,
		DisplayName:   u.displayName,
		IsFriend:      isFriend,
	}, nil
}

func parseCookieValue(cookieHeader, name string) string {
	for _, part := range strings.Split(cookieHeader, ";") {
		kv := strings.SplitN(strings.TrimSpace(part), "=", 2)
		if len(kv) == 2 && strings.TrimSpace(kv[0]) == name {
			return strings.TrimSpace(kv[1])
		}
	}
	return ""
}
