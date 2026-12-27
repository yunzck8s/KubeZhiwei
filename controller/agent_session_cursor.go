package controller

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/yunzck8s/KubeZhiwei/middle"
	"github.com/yunzck8s/KubeZhiwei/service"
	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/gin-gonic/gin"
)

const (
	agentSessionOpaqueCursorPrefix = "asp1."
	agentSessionCursorPurpose      = "kubea:agent-session-page:v1:"
	maxAgentSessionCursorBytes     = 2048
	agentSessionCursorTTL          = time.Hour
)

var (
	errInvalidAgentSessionCursor = errors.New("invalid agent session cursor")
	nowAgentSessionCursor        = time.Now
)

var standaloneAgentSessionCursorCipher = sync.OnceValues(func() (*store.SecretCipher, error) {
	var key [32]byte
	if _, err := rand.Read(key[:]); err != nil {
		return nil, err
	}
	return store.NewSecretCipher(hex.EncodeToString(key[:]))
})

type agentSessionCursorPayload struct {
	Before    time.Time `json:"before"`
	ID        string    `json:"id"`
	Subject   string    `json:"subject"`
	ExpiresAt int64     `json:"expires_at"`
}

func agentSessionCursorCipher() (*store.SecretCipher, error) {
	if rt := service.GetHARuntime(); rt != nil {
		if rt.Cipher != nil {
			return rt.Cipher, nil
		}
		if rt.HAEnabled {
			return nil, store.ErrSecretKeyMissing
		}
	}
	return standaloneAgentSessionCursorCipher()
}

func agentSessionCursorSubject(ctx *gin.Context) string {
	if p := middle.GetPrincipal(ctx); p != nil {
		return strings.TrimSpace(p.User.ID)
	}
	return ""
}

func encodeAgentSessionCursor(ctx *gin.Context, before time.Time, id string) (string, error) {
	payload := agentSessionCursorPayload{
		Before: before.UTC(), ID: id, Subject: agentSessionCursorSubject(ctx),
		ExpiresAt: nowAgentSessionCursor().Add(agentSessionCursorTTL).Unix(),
	}
	plain, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	cipher, err := agentSessionCursorCipher()
	if err != nil {
		return "", err
	}
	sealed, err := cipher.SealRawURL(agentSessionCursorPurpose, agentSessionCursorPurpose+string(plain))
	if err != nil {
		return "", err
	}
	token := agentSessionOpaqueCursorPrefix + sealed
	if len(token) > maxAgentSessionCursorBytes {
		return "", errInvalidAgentSessionCursor
	}
	return token, nil
}

func decodeAgentSessionCursor(ctx *gin.Context, token string) (time.Time, string, error) {
	if len(token) > maxAgentSessionCursorBytes || !strings.HasPrefix(token, agentSessionOpaqueCursorPrefix) {
		return time.Time{}, "", errInvalidAgentSessionCursor
	}
	sealed := strings.TrimPrefix(token, agentSessionOpaqueCursorPrefix)
	if sealed == "" {
		return time.Time{}, "", errInvalidAgentSessionCursor
	}
	cipher, err := agentSessionCursorCipher()
	if err != nil {
		return time.Time{}, "", errInvalidAgentSessionCursor
	}
	plain, err := cipher.OpenRawURL(agentSessionCursorPurpose, sealed)
	if err != nil || !strings.HasPrefix(plain, agentSessionCursorPurpose) {
		return time.Time{}, "", errInvalidAgentSessionCursor
	}
	var payload agentSessionCursorPayload
	if err := json.Unmarshal([]byte(strings.TrimPrefix(plain, agentSessionCursorPurpose)), &payload); err != nil {
		return time.Time{}, "", errInvalidAgentSessionCursor
	}
	if payload.Before.IsZero() || payload.ID == "" || payload.ID != strings.TrimSpace(payload.ID) ||
		payload.Subject != agentSessionCursorSubject(ctx) || payload.ExpiresAt <= nowAgentSessionCursor().Unix() {
		return time.Time{}, "", errInvalidAgentSessionCursor
	}
	return payload.Before.UTC(), payload.ID, nil
}
