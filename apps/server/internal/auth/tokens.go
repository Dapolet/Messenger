package auth

import (
	"errors"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"bloom/server/internal/secret"
)

// TokenPair is what a login/refresh produces.
type TokenPair struct {
	AccessToken   string
	RefreshToken  string
	RefreshLookup string
	RefreshHash   string
	ExpiresIn     int64
}

const (
	argonMemory  = 64 * 1024
	argonTime    = 1
	argonThreads = 4
	argonKeyLen  = 32
	argonSaltLen = 16
)

var errMalformedHash = errors.New("auth: malformed stored token hash")

// The opaque-token primitives moved to internal/secret when bots needed the same
// scheme. They are not duplicated here on purpose: the argon2id parameters are
// security parameters, and a second copy of the block is a second set of
// parameters that can drift from the first with no compiler or test signal —
// leaving the higher-privilege credential verified more weakly than the one it
// was modelled on. internal/secret is the single definition, and these are thin
// aliases so the auth call sites and their tests keep reading the same.
var (
	newRefreshToken    = secret.New
	lookupHash         = secret.LookupHash
	hashRefreshToken   = secret.Hash
	verifyRefreshToken = secret.Verify
)

// AccessClaims carries the fields the gateway and HTTP handlers rely on.
type AccessClaims struct {
	SessionID string `json:"sid"`
	jwt.RegisteredClaims
}

func (s *AuthService) signAccessToken(userID, sessionID string) (string, time.Time, error) {
	now := time.Now()
	exp := now.Add(s.cfg.AccessTokenTTL)
	claims := AccessClaims{
		SessionID: sessionID,
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   userID,
			Issuer:    "bloom",
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(exp),
		},
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	ss, err := tok.SignedString([]byte(s.cfg.JWTSecret))
	return ss, exp, err
}

// ParseAccessToken validates a bearer token and returns its claims. The keys
// are constrained: issuer must be "bloom" (nothing else may sign for this API)
// and the algorithm must be exactly HS256, never "none" or a family that lets
// a mixed-key confusion attack through.
func (s *AuthService) ParseAccessToken(tokenStr string) (*AccessClaims, error) {
	tok, err := jwt.ParseWithClaims(tokenStr, &AccessClaims{}, func(t *jwt.Token) (any, error) {
		if _, ok := t.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, errors.New("auth: unexpected signing method")
		}
		return []byte(s.cfg.JWTSecret), nil
	}, jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}), jwt.WithIssuer("bloom"))
	if err != nil {
		return nil, err
	}
	claims, ok := tok.Claims.(*AccessClaims)
	if !ok || !tok.Valid || claims.Subject == "" || claims.SessionID == "" {
		return nil, errors.New("auth: invalid token claims")
	}
	return claims, nil
}
