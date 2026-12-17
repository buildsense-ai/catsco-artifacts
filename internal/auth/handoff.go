package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

const (
	// AppSessionCookieName is the per-subdomain HttpOnly cookie minted by /__catsco_auth.
	AppSessionCookieName = "catsco_app_session"

	// HandoffCodeTTL is the lifetime of a short-lived single-use handoff_code.
	HandoffCodeTTL = 30 * time.Second

	// AppSessionTTL is the rolling lifetime of a per-subdomain catsco_app_session cookie.
	AppSessionTTL = 7 * 24 * time.Hour

	handoffSigningPrefix    = "catsco-handoff-v1:"
	appSessionSigningPrefix = "catsco-appsess-v1:"
)

// HandoffClaims is the signed JSON payload carried inside a cross-domain handoff_code.
// Wire format: base64url(JSON) + "." + base64url(HMAC-SHA256(secret, "catsco-handoff-v1:" + payloadB64)).
type HandoffClaims struct {
	UserID      string `json:"user_id"`
	DisplayName string `json:"display_name,omitempty"`
	Slug        string `json:"slug"`
	Nonce       string `json:"nonce"`
	Exp         int64  `json:"exp"`
}

// AppSessionClaims is the signed JSON payload stored inside a per-subdomain catsco_app_session cookie.
// Wire format: base64url(JSON) + "." + base64url(HMAC-SHA256(secret, "catsco-appsess-v1:" + payloadB64)).
type AppSessionClaims struct {
	UserID      string `json:"user_id"`
	DisplayName string `json:"display_name,omitempty"`
	Slug        string `json:"slug"`
	Iat         int64  `json:"iat"`
	Exp         int64  `json:"exp"`
}

// HandoffCodec mints and validates short-lived single-use handoff codes and
// per-subdomain rolling session cookies.
type HandoffCodec struct {
	secret []byte
	now    func() time.Time

	mu         sync.Mutex
	usedNonces map[string]int64 // nonce -> expiry unix timestamp
}

// NewHandoffCodec creates a HandoffCodec using secret. When secret is empty, an
// ephemeral 32-byte random secret is generated so tokens are always signed.
func NewHandoffCodec(secret string, now func() time.Time) *HandoffCodec {
	key := []byte(strings.TrimSpace(secret))
	if len(key) == 0 {
		key = make([]byte, 32)
		_, _ = rand.Read(key)
	}
	if now == nil {
		now = time.Now
	}
	return &HandoffCodec{
		secret:     key,
		now:        now,
		usedNonces: make(map[string]int64),
	}
}

// MintHandoffCode creates a short-lived (30s) single-use HMAC-signed handoff_code
// scoped to the given Artifact slug.
func (c *HandoffCodec) MintHandoffCode(userID, displayName, slug string) (string, error) {
	userID = strings.TrimSpace(userID)
	slug = strings.ToLower(strings.TrimSpace(slug))
	if userID == "" {
		return "", errors.New("user_id is required")
	}
	if slug == "" {
		return "", errors.New("slug is required")
	}
	nonceBytes := make([]byte, 16)
	if _, err := rand.Read(nonceBytes); err != nil {
		return "", fmt.Errorf("generate handoff nonce: %w", err)
	}

	now := c.now().UTC()
	claims := HandoffClaims{
		UserID:      userID,
		DisplayName: strings.TrimSpace(displayName),
		Slug:        slug,
		Nonce:       hex.EncodeToString(nonceBytes),
		Exp:         now.Add(HandoffCodeTTL).Unix(),
	}
	return c.sign(handoffSigningPrefix, claims)
}

// VerifyAndConsumeHandoffCode validates signature, expiry, target slug, and
// single-use replay status for code.
func (c *HandoffCodec) VerifyAndConsumeHandoffCode(code, expectedSlug string) (HandoffClaims, error) {
	var claims HandoffClaims
	if err := c.verify(handoffSigningPrefix, code, &claims); err != nil {
		return HandoffClaims{}, err
	}
	claims.UserID = strings.TrimSpace(claims.UserID)
	claims.Slug = strings.ToLower(strings.TrimSpace(claims.Slug))
	claims.Nonce = strings.TrimSpace(claims.Nonce)
	if claims.UserID == "" || claims.Slug == "" || claims.Nonce == "" || claims.Exp <= 0 {
		return HandoffClaims{}, errors.New("invalid handoff code claims")
	}

	nowUnix := c.now().UTC().Unix()
	if nowUnix > claims.Exp {
		return HandoffClaims{}, errors.New("handoff code expired")
	}
	if !strings.EqualFold(claims.Slug, strings.TrimSpace(expectedSlug)) {
		return HandoffClaims{}, errors.New("handoff code slug mismatch")
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	for nonce, exp := range c.usedNonces {
		if nowUnix > exp {
			delete(c.usedNonces, nonce)
		}
	}
	if _, replayed := c.usedNonces[claims.Nonce]; replayed {
		return HandoffClaims{}, errors.New("handoff code already used")
	}
	c.usedNonces[claims.Nonce] = claims.Exp

	return claims, nil
}

// MintAppSession creates a 7-day signed cookie token bound to a single Artifact slug.
func (c *HandoffCodec) MintAppSession(userID, displayName, slug string) (string, time.Time, error) {
	userID = strings.TrimSpace(userID)
	slug = strings.ToLower(strings.TrimSpace(slug))
	if userID == "" {
		return "", time.Time{}, errors.New("user_id is required")
	}
	if slug == "" {
		return "", time.Time{}, errors.New("slug is required")
	}

	now := c.now().UTC()
	exp := now.Add(AppSessionTTL)
	claims := AppSessionClaims{
		UserID:      userID,
		DisplayName: strings.TrimSpace(displayName),
		Slug:        slug,
		Iat:         now.Unix(),
		Exp:         exp.Unix(),
	}
	token, err := c.sign(appSessionSigningPrefix, claims)
	if err != nil {
		return "", time.Time{}, err
	}
	return token, exp, nil
}

// VerifyAppSession validates a catsco_app_session cookie token for expectedSlug.
func (c *HandoffCodec) VerifyAppSession(token, expectedSlug string) (AppSessionClaims, error) {
	var claims AppSessionClaims
	if err := c.verify(appSessionSigningPrefix, token, &claims); err != nil {
		return AppSessionClaims{}, err
	}
	claims.UserID = strings.TrimSpace(claims.UserID)
	claims.Slug = strings.ToLower(strings.TrimSpace(claims.Slug))
	if claims.UserID == "" || claims.Slug == "" || claims.Exp <= 0 {
		return AppSessionClaims{}, errors.New("invalid app session claims")
	}
	if c.now().UTC().Unix() > claims.Exp {
		return AppSessionClaims{}, errors.New("app session expired")
	}
	if !strings.EqualFold(claims.Slug, strings.TrimSpace(expectedSlug)) {
		return AppSessionClaims{}, errors.New("app session slug mismatch")
	}
	return claims, nil
}

func (c *HandoffCodec) sign(prefix string, payload any) (string, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("marshal token payload: %w", err)
	}
	payloadB64 := base64.RawURLEncoding.EncodeToString(raw)
	sig := c.computeMAC(prefix, payloadB64)
	return payloadB64 + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}

func (c *HandoffCodec) verify(prefix, token string, out any) error {
	parts := strings.Split(strings.TrimSpace(token), ".")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return errors.New("malformed signed token")
	}
	gotSig, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return errors.New("invalid token signature encoding")
	}
	wantSig := c.computeMAC(prefix, parts[0])
	if !hmac.Equal(gotSig, wantSig) {
		return errors.New("invalid token signature")
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return errors.New("invalid token payload encoding")
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return errors.New("invalid token payload json")
	}
	return nil
}

func (c *HandoffCodec) computeMAC(prefix, payloadB64 string) []byte {
	mac := hmac.New(sha256.New, c.secret)
	mac.Write([]byte(prefix))
	mac.Write([]byte(payloadB64))
	return mac.Sum(nil)
}
