package gateway

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strings"

	"github.com/google/uuid"
)

var clientSessionHeaders = []string{
	"X-SoloAPI-Session-Id",
	"X-Session-Affinity",
	"session_id",
	"session-id",
	"X-Session-Id",
	"X-Conversation-Id",
	"conversation_id",
	"X-Opencode-Session",
}

// ClientSessionHint extracts an explicit caller conversation identifier from headers or body hints.
func ClientSessionHint(headers http.Header, body map[string]any) string {
	for _, h := range clientSessionHeaders {
		if v := strings.TrimSpace(headers.Get(h)); v != "" {
			return v
		}
	}
	if body != nil {
		if k, _ := body["prompt_cache_key"].(string); strings.TrimSpace(k) != "" {
			return strings.TrimSpace(k)
		}
		if meta, ok := body["metadata"].(map[string]any); ok {
			if uid, _ := meta["user_id"].(string); strings.TrimSpace(uid) != "" {
				return strings.TrimSpace(uid)
			}
		}
	}
	return ""
}

// ConversationSeed computes a stable fingerprint of a conversation's opening system + first user turn
// across OpenAI Chat, Anthropic Messages, and OpenAI Responses request bodies.
func ConversationSeed(body map[string]any) string {
	if body == nil {
		return ""
	}
	msgs, _ := body["messages"].([]any)
	if len(msgs) == 0 {
		msgs, _ = body["input"].([]any)
	}
	var firstUserContent any
	var firstSystemContent any
	if sys, ok := body["system"]; ok && sys != nil {
		firstSystemContent = sys
	} else if instr, ok := body["instructions"]; ok && instr != nil {
		firstSystemContent = instr
	}

	for _, raw := range msgs {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		role, _ := m["role"].(string)
		if firstUserContent == nil && role == "user" {
			firstUserContent = m["content"]
		}
		if firstSystemContent == nil && (role == "system" || role == "developer") {
			firstSystemContent = m["content"]
		}
		if firstUserContent != nil && firstSystemContent != nil {
			break
		}
	}

	partStr := func(v any) string {
		if v == nil {
			return ""
		}
		if s, ok := v.(string); ok {
			return s
		}
		b, _ := json.Marshal(v)
		return string(b)
	}

	seed := partStr(firstSystemContent) + "\x00" + partStr(firstUserContent)
	if len(seed) > 4096 {
		seed = seed[:4096]
	}
	return seed
}

// SessionAffinityID returns a deterministic opaque conversation identifier scoped to the tenant+principal,
// never exposing raw workspace, app, user, or API key UUIDs upstream.
func SessionAffinityID(wsID, appID uuid.UUID, principalKey string, headers http.Header, body map[string]any) string {
	hint := ClientSessionHint(headers, body)
	seedPart := "conversation:" + ConversationSeed(body)
	if hint != "" {
		seedPart = "client:" + hint
	}
	full := fmt.Sprintf("%s:%s:%s:%s", wsID.String(), appID.String(), principalKey, seedPart)
	return stableOpaqueSessionID(full)
}

func stableOpaqueSessionID(seed string) string {
	hashes := [4]uint32{0x811c9dc5, 0x9e3779b9, 0x85ebca6b, 0xc2b2ae35}
	for i := 0; i < len(seed); i++ {
		c := uint32(seed[i])
		for hIdx := range hashes {
			hashes[hIdx] = (hashes[hIdx] ^ c ^ uint32(hIdx)) * 0x01000193
		}
	}
	hexStr := fmt.Sprintf("%08x%08x%08x%08x", hashes[0], hashes[1], hashes[2], hashes[3])
	return fmt.Sprintf("soloapi-%s-%s-%s-%s-%s", hexStr[0:8], hexStr[8:12], hexStr[12:16], hexStr[16:20], hexStr[20:32])
}

// SeededUnit maps a string deterministically onto (0, 1) for stable cache-affinity route selection.
func SeededUnit(seed string) float64 {
	var hash uint32 = 0x811c9dc5
	for i := 0; i < len(seed); i++ {
		hash = (hash ^ uint32(seed[i])) * 0x01000193
	}
	hash ^= hash >> 16
	hash *= 0x85ebca6b
	hash ^= hash >> 13
	hash *= 0xc2b2ae35
	hash ^= hash >> 16
	u := float64(hash) / float64(0x100000000)
	return math.Max(1e-12, u)
}

// ApplySessionAffinityHeaders propagates an opaque session_id header if not already provided.
func ApplySessionAffinityHeaders(headers http.Header, sessionID string) {
	if sessionID == "" {
		return
	}
	if headers.Get("session_id") == "" {
		headers.Set("session_id", sessionID)
	}
}
