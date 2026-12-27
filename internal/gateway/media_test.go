package gateway_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"io"
	"io/fs"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/JiugeLi/soloapi/internal/account"
	"github.com/JiugeLi/soloapi/internal/analytics"
	"github.com/JiugeLi/soloapi/internal/auth"
	"github.com/JiugeLi/soloapi/internal/billing"
	"github.com/JiugeLi/soloapi/internal/capability"
	"github.com/JiugeLi/soloapi/internal/db"
	"github.com/JiugeLi/soloapi/internal/gateway"
	"github.com/JiugeLi/soloapi/migrations"
)

func setupMediaGatewayEnv(t *testing.T) (*testEnv, *gateway.Handler) {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://soloapi:soloapi@127.0.0.1:5432/soloapi_test?sslmode=disable"
	}
	ctx := context.Background()
	pool, err := db.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect test db: %v", err)
	}
	t.Cleanup(pool.Close)

	if err := db.Migrate(ctx, pool, migrations.FS); err != nil {
		t.Fatalf("migrate test db: %v", err)
	}
	if _, err := pool.Exec(ctx, `TRUNCATE workspaces CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}

	authSvc := auth.NewService(pool)
	ledger := billing.NewLedger(pool)
	accHandler := account.NewHandler(pool)
	capStore := capability.NewStore(pool, testMasterKey)
	logger := analytics.NewWriter(pool)
	gw := gateway.NewHandler(pool, capStore, ledger, logger, testMasterKey)

	r := chi.NewRouter()
	r.Use(authSvc.WorkspaceMiddleware)
	authSvc.RegisterRoutes(r)
	ledger.RegisterRoutes(r, authSvc)
	accHandler.RegisterRoutes(r, authSvc)
	capStore.RegisterRoutes(r, authSvc)
	logger.RegisterRoutes(r, authSvc)
	gw.RegisterRoutes(r, authSvc)

	initRes, err := authSvc.SetupInit(ctx, auth.SetupInitInput{
		WorkspaceName: "Media Test",
		WorkspaceSlug: "media-test",
		Email:         "owner@soloapi.dev",
		Password:      "StrongPass123!",
	})
	if err != nil {
		t.Fatalf("setup init: %v", err)
	}

	w, err := ledger.Credit(ctx, billing.CreditInput{
		WorkspaceID:    initRes.WorkspaceID,
		AppID:          initRes.AppID,
		UserID:         initRes.UserID,
		AmountNanoUSD:  10 * billing.NanoUSDPerUSD,
		EntryType:      "admin_credit",
		IdempotencyKey: "seed-media-10-usd",
	})
	if err != nil {
		t.Fatalf("credit: %v", err)
	}

	rec := reqJSON(t, r, http.MethodPost, "/api/v1/api-keys", initRes.Token, nil, map[string]any{"name": "media-key"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create api key: %d %s", rec.Code, rec.Body.String())
	}
	var keyRes struct {
		Key string `json:"key"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &keyRes)

	env := &testEnv{
		handler:   r,
		pool:      pool,
		ledger:    ledger,
		logger:    logger,
		wsID:      initRes.WorkspaceID,
		appID:     initRes.AppID,
		userID:    initRes.UserID,
		walletID:  w.ID,
		sessToken: initRes.Token,
		apiKey:    keyRes.Key,
	}
	t.Cleanup(func() {
		c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		logger.Close(c)
	})
	return env, gw
}

func buildTestWAVBytes(seconds int, sampleRate uint32) []byte {
	byteRate := sampleRate * 2 // mono 16-bit PCM
	dataLen := int(byteRate) * seconds
	var buf bytes.Buffer
	buf.WriteString("RIFF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(36+dataLen))
	buf.WriteString("WAVE")
	buf.WriteString("fmt ")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(16))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1)) // PCM
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1)) // channels
	_ = binary.Write(&buf, binary.LittleEndian, sampleRate)
	_ = binary.Write(&buf, binary.LittleEndian, byteRate)
	_ = binary.Write(&buf, binary.LittleEndian, uint16(2))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(16))
	buf.WriteString("data")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(dataLen))
	buf.Write(make([]byte, dataLen))
	return buf.Bytes()
}

func TestMigration0009UpgradeFrom0008(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://soloapi:soloapi@127.0.0.1:5432/soloapi_test?sslmode=disable"
	}
	ctx := context.Background()
	pool, err := db.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect test db: %v", err)
	}
	defer pool.Close()

	if _, err := pool.Exec(ctx, `DROP SCHEMA public CASCADE; CREATE SCHEMA public;`); err != nil {
		t.Fatalf("reset schema: %v", err)
	}
	if _, err := pool.Exec(ctx, `CREATE TABLE schema_migrations (version TEXT PRIMARY KEY, applied_at TIMESTAMPTZ NOT NULL DEFAULT NOW())`); err != nil {
		t.Fatalf("create schema_migrations: %v", err)
	}
	entries, err := fs.ReadDir(migrations.FS, ".")
	if err != nil {
		t.Fatalf("read migrations dir: %v", err)
	}
	var pre []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".sql") && e.Name() < "0009" {
			pre = append(pre, e.Name())
		}
	}
	sort.Strings(pre)
	for _, fname := range pre {
		raw, err := migrations.FS.ReadFile(fname)
		if err != nil {
			t.Fatalf("read %s: %v", fname, err)
		}
		if _, err := pool.Exec(ctx, string(raw)); err != nil {
			t.Fatalf("apply %s: %v", fname, err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO schema_migrations (version) VALUES ($1)`, fname); err != nil {
			t.Fatalf("record %s: %v", fname, err)
		}
	}

	if err := db.Migrate(ctx, pool, migrations.FS); err != nil {
		t.Fatalf("upgrade to 0009: %v", err)
	}

	var hasVideoJobs, hasAnomalyCol bool
	_ = pool.QueryRow(ctx, `SELECT to_regclass('video_jobs') IS NOT NULL`).Scan(&hasVideoJobs)
	_ = pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM information_schema.columns WHERE table_name='request_logs' AND column_name='usage_anomaly')`).Scan(&hasAnomalyCol)
	if !hasVideoJobs || !hasAnomalyCol {
		t.Fatalf("expected 0009 schema objects: video_jobs=%v usage_anomaly=%v", hasVideoJobs, hasAnomalyCol)
	}
}

func TestImagesGenerationsAndEditsWithSizeLimit(t *testing.T) {
	env, gw := setupMediaGatewayEnv(t)
	ctx := context.Background()

	var (
		upstreamCalls atomic.Int32
		seenPath      string
		seenModel     string
		seenPrompt    string
		mu            sync.Mutex
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		mu.Lock()
		seenPath = r.URL.Path
		mu.Unlock()
		if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
			_ = r.ParseMultipartForm(4 << 20)
			mu.Lock()
			seenModel = r.FormValue("model")
			seenPrompt = r.FormValue("prompt")
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"data":[{"url":"https://img.test/edited.png"}]}`)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		seenModel, _ = body["model"].(string)
		seenPrompt, _ = body["prompt"].(string)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[{"b64_json":"aQ=="},{"b64_json":"ag=="}]}`)
	}))
	defer upstream.Close()

	provID := createProvider(t, env, "img-prov", "openai", upstream.URL, "sk-img")
	capID := createCapability(t, env, map[string]any{
		"kind":                 "tool",
		"slug":                 "gpt-image-1",
		"name":                 "GPT Image 1",
		"pricing_unit":         "image",
		"unit_price_nano_usd":  50_000_000, // $0.05/image
		"procurement_nano_usd": 20_000_000,
	})
	createRoute(t, env, capID, provID, "gpt-image-upstream", "", 10)

	// 1. /v1/images/generations with n=2 -> $0.10 billed
	genRec := reqJSON(t, env.handler, http.MethodPost, "/v1/images/generations", env.apiKey, nil, map[string]any{
		"model":  "gpt-image-1",
		"prompt": "A sunny mountain",
		"n":      2,
	})
	if genRec.Code != http.StatusOK {
		t.Fatalf("images/generations: %d %s", genRec.Code, genRec.Body.String())
	}
	if seenPath != "/v1/images/generations" || seenModel != "gpt-image-upstream" || seenPrompt != "A sunny mountain" {
		t.Fatalf("unexpected upstream generation call: path=%s model=%s prompt=%s", seenPath, seenModel, seenPrompt)
	}

	w1, _ := env.ledger.GetWallet(ctx, env.wsID, env.appID, env.userID)
	if w1.BalanceNanoUSD != 10*billing.NanoUSDPerUSD-100_000_000 {
		t.Fatalf("expected $0.10 debited for 2 images, got balance=%d", w1.BalanceNanoUSD)
	}

	// 2. /v1/images/edits via multipart/form-data -> $0.05 billed
	var mbuf bytes.Buffer
	mw := multipart.NewWriter(&mbuf)
	_ = mw.WriteField("model", "gpt-image-1")
	_ = mw.WriteField("prompt", "Add rainbow")
	fw, _ := mw.CreateFormFile("image", "photo.png")
	_, _ = fw.Write([]byte("fake-png-bytes"))
	_ = mw.Close()

	req := httptest.NewRequest(http.MethodPost, "/v1/images/edits", &mbuf)
	req.Header.Set("Authorization", "Bearer "+env.apiKey)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	editRec := httptest.NewRecorder()
	env.handler.ServeHTTP(editRec, req)
	if editRec.Code != http.StatusOK || !strings.Contains(editRec.Body.String(), "edited.png") {
		t.Fatalf("images/edits: %d %s", editRec.Code, editRec.Body.String())
	}
	if seenPath != "/v1/images/edits" || seenModel != "gpt-image-upstream" || seenPrompt != "Add rainbow" {
		t.Fatalf("unexpected upstream edit call: path=%s model=%s prompt=%s", seenPath, seenModel, seenPrompt)
	}

	w2, _ := env.ledger.GetWallet(ctx, env.wsID, env.appID, env.userID)
	if w2.BalanceNanoUSD != w1.BalanceNanoUSD-50_000_000 {
		t.Fatalf("expected $0.05 debited for 1 edited image, got balance=%d", w2.BalanceNanoUSD)
	}

	// 3. Enforce multipart limit -> 413 with 0 upstream calls and 0 debit
	gw.SetMaxUploadBytes(64)
	t.Cleanup(func() { gw.SetMaxUploadBytes(0) })
	callsBefore := upstreamCalls.Load()
	bigReq := httptest.NewRequest(http.MethodPost, "/v1/images/edits", bytes.NewReader(bytes.Repeat([]byte("a"), 256)))
	bigReq.Header.Set("Authorization", "Bearer "+env.apiKey)
	bigReq.Header.Set("Content-Type", "multipart/form-data; boundary=abc")
	bigRec := httptest.NewRecorder()
	env.handler.ServeHTTP(bigRec, bigReq)
	if bigRec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 on oversized upload, got %d %s", bigRec.Code, bigRec.Body.String())
	}
	if upstreamCalls.Load() != callsBefore {
		t.Fatalf("oversized upload must not reach upstream")
	}
	w3, _ := env.ledger.GetWallet(ctx, env.wsID, env.appID, env.userID)
	if w3.BalanceNanoUSD != w2.BalanceNanoUSD {
		t.Fatalf("oversized upload must not debit wallet")
	}
}

func TestAudioSpeechAndTranscriptions(t *testing.T) {
	env, gw := setupMediaGatewayEnv(t)
	ctx := context.Background()

	wavSpeech := buildTestWAVBytes(4, 8000) // 4 seconds
	wavUpload := buildTestWAVBytes(6, 8000) // 6 seconds

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/audio/speech":
			w.Header().Set("Content-Type", "audio/wav")
			_, _ = w.Write(wavSpeech)
		case "/v1/audio/transcriptions":
			_ = r.ParseMultipartForm(4 << 20)
			if r.FormValue("model") != "whisper-up" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"text":"hello soloapi"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()

	provID := createProvider(t, env, "audio-prov", "openai", upstream.URL, "sk-audio")
	ttsCap := createCapability(t, env, map[string]any{
		"kind": "tool", "slug": "tts-1", "name": "TTS 1",
		"pricing_unit": "second", "unit_price_nano_usd": 10_000_000, // $0.01/sec
	})
	createRoute(t, env, ttsCap, provID, "tts-up", "", 10)

	asrCap := createCapability(t, env, map[string]any{
		"kind": "tool", "slug": "whisper-1", "name": "Whisper 1",
		"pricing_unit": "minute", "unit_price_nano_usd": 60_000_000, // $0.06/min ($0.001/sec -> 6s = $0.006 = 6_000_000)
	})
	createRoute(t, env, asrCap, provID, "whisper-up", "", 10)

	// 1. Speech (4s WAV -> $0.04)
	ttsRec := reqJSON(t, env.handler, http.MethodPost, "/v1/audio/speech", env.apiKey, nil, map[string]any{
		"model": "tts-1", "input": "hello", "voice": "alloy", "response_format": "wav",
	})
	if ttsRec.Code != http.StatusOK || len(ttsRec.Body.Bytes()) != len(wavSpeech) {
		t.Fatalf("audio/speech: %d len=%d", ttsRec.Code, ttsRec.Body.Len())
	}
	w1, _ := env.ledger.GetWallet(ctx, env.wsID, env.appID, env.userID)
	if w1.BalanceNanoUSD != 10*billing.NanoUSDPerUSD-40_000_000 {
		t.Fatalf("expected $0.04 charge for 4s WAV speech, got balance=%d", w1.BalanceNanoUSD)
	}

	// 2. Transcriptions (6s WAV @ $0.06/min -> $0.006 = 6_000_000)
	var abuf bytes.Buffer
	amw := multipart.NewWriter(&abuf)
	_ = amw.WriteField("model", "whisper-1")
	afw, _ := amw.CreateFormFile("file", "clip.wav")
	_, _ = afw.Write(wavUpload)
	_ = amw.Close()

	req := httptest.NewRequest(http.MethodPost, "/v1/audio/transcriptions", &abuf)
	req.Header.Set("Authorization", "Bearer "+env.apiKey)
	req.Header.Set("Content-Type", amw.FormDataContentType())
	asrRec := httptest.NewRecorder()
	env.handler.ServeHTTP(asrRec, req)
	if asrRec.Code != http.StatusOK || !strings.Contains(asrRec.Body.String(), "hello soloapi") {
		t.Fatalf("audio/transcriptions: %d %s", asrRec.Code, asrRec.Body.String())
	}
	w2, _ := env.ledger.GetWallet(ctx, env.wsID, env.appID, env.userID)
	if w2.BalanceNanoUSD != w1.BalanceNanoUSD-6_000_000 {
		t.Fatalf("expected 6_000_000 charge for 6s @ $0.06/min, got balance=%d (prev %d)", w2.BalanceNanoUSD, w1.BalanceNanoUSD)
	}

	// 3. Oversized audio upload -> 413
	gw.SetMaxUploadBytes(128)
	t.Cleanup(func() { gw.SetMaxUploadBytes(0) })
	bigReq := httptest.NewRequest(http.MethodPost, "/v1/audio/transcriptions", bytes.NewReader(wavUpload))
	bigReq.Header.Set("Authorization", "Bearer "+env.apiKey)
	bigReq.Header.Set("Content-Type", amw.FormDataContentType())
	bigRec := httptest.NewRecorder()
	env.handler.ServeHTTP(bigRec, bigReq)
	if bigRec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 on oversized audio upload, got %d", bigRec.Code)
	}
}

func TestDurableVideosLifecycleRestartAndDeletion(t *testing.T) {
	env, _ := setupMediaGatewayEnv(t)
	ctx := context.Background()

	var (
		mu          sync.Mutex
		seq         int
		jobStatus   = make(map[string]string)
		deletedJobs = make(map[string]bool)
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/videos":
			mu.Lock()
			seq++
			id := "up_vid_" + string(rune('0'+seq))
			jobStatus[id] = "queued"
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "status": "queued"})

		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/content"):
			w.Header().Set("Content-Type", "video/mp4")
			_, _ = w.Write([]byte("MP4VIDEOSTREAM"))

		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/videos/"):
			id := strings.TrimPrefix(r.URL.Path, "/v1/videos/")
			mu.Lock()
			st := jobStatus[id]
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "status": st})

		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/v1/videos/"):
			id := strings.TrimPrefix(r.URL.Path, "/v1/videos/")
			mu.Lock()
			deletedJobs[id] = true
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"deleted":true}`)

		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()

	provID := createProvider(t, env, "vid-prov", "openai", upstream.URL, "sk-vid")
	vidCap := createCapability(t, env, map[string]any{
		"kind": "tool", "slug": "sora-2", "name": "Sora 2",
		"pricing_unit": "second", "unit_price_nano_usd": 50_000_000, // $0.05/sec -> 4s = $0.20 (200_000_000)
	})
	createRoute(t, env, vidCap, provID, "sora-up", "", 10)

	// 1. Create video job 1 (4 seconds) -> queued + hold reserved ($0.20)
	rec1 := reqJSON(t, env.handler, http.MethodPost, "/v1/videos", env.apiKey, nil, map[string]any{
		"model": "sora-2", "prompt": "Ocean waves", "seconds": 4, "size": "1280x720",
	})
	if rec1.Code != http.StatusCreated {
		t.Fatalf("create video 1: %d %s", rec1.Code, rec1.Body.String())
	}
	var v1 gateway.VideoJob
	_ = json.Unmarshal(rec1.Body.Bytes(), &v1)
	if v1.Status != "queued" || v1.UpstreamJobID == "" {
		t.Fatalf("unexpected v1: %+v", v1)
	}
	if v1.CostKnown {
		t.Fatalf("video capability without procurement price must expose cost_known=false: %+v", v1)
	}

	w1, _ := env.ledger.GetWallet(ctx, env.wsID, env.appID, env.userID)
	if w1.ReservedNanoUSD != 200_000_000 || w1.BalanceNanoUSD != 10*billing.NanoUSDPerUSD {
		t.Fatalf("expected $0.20 reserved while queued, got %+v", w1)
	}

	// 2. Verify content fails while queued (409) and cross-user access returns 404
	notReadyRec := reqJSON(t, env.handler, http.MethodGet, "/v1/videos/"+v1.ID.String()+"/content", env.apiKey, nil, nil)
	if notReadyRec.Code != http.StatusConflict {
		t.Fatalf("expected 409 for pending video content, got %d", notReadyRec.Code)
	}

	otherUser, otherTok, err := auth.NewService(env.pool).Register(ctx, env.wsID, env.appID, "other-vid@test.dev", "OtherPass123!", "Other")
	if err != nil {
		t.Fatal(err)
	}
	_ = otherUser
	otherKeyRec := reqJSON(t, env.handler, http.MethodPost, "/api/v1/api-keys", otherTok, nil, map[string]any{"name": "other"})
	var otherKey struct {
		Key string `json:"key"`
	}
	_ = json.Unmarshal(otherKeyRec.Body.Bytes(), &otherKey)

	if crossRec := reqJSON(t, env.handler, http.MethodGet, "/v1/videos/"+v1.ID.String(), otherKey.Key, nil, nil); crossRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 cross-user video access, got %d %s", crossRec.Code, crossRec.Body.String())
	}

	// 3. Simulate restart: mark upstream completed, create fresh Gateway handler, run ReconcilePendingVideos
	mu.Lock()
	jobStatus[v1.UpstreamJobID] = "completed"
	mu.Unlock()

	freshGW := gateway.NewHandler(env.pool, capability.NewStore(env.pool, testMasterKey), env.ledger, env.logger, testMasterKey)
	checked, completed, released, err := freshGW.ReconcilePendingVideos(ctx)
	if err != nil || checked != 1 || completed != 1 || released != 0 {
		t.Fatalf("reconcile failed: checked=%d completed=%d released=%d err=%v", checked, completed, released, err)
	}

	w2, _ := env.ledger.GetWallet(ctx, env.wsID, env.appID, env.userID)
	if w2.BalanceNanoUSD != 10*billing.NanoUSDPerUSD-200_000_000 || w2.ReservedNanoUSD != 0 {
		t.Fatalf("expected $0.20 settled once, got %+v", w2)
	}

	// GET content streams MP4 bytes
	cntRec := reqJSON(t, env.handler, http.MethodGet, "/v1/videos/"+v1.ID.String()+"/content", env.apiKey, nil, nil)
	if cntRec.Code != http.StatusOK || cntRec.Body.String() != "MP4VIDEOSTREAM" {
		t.Fatalf("expected MP4 stream, got %d %q", cntRec.Code, cntRec.Body.String())
	}
	if got := cntRec.Header().Get("X-SoloAPI-Charge-Nano-USD"); got != "200000000" {
		t.Fatalf("X-SoloAPI-Charge-Nano-USD = %q, want 200000000", got)
	}

	// 4. Create video 2 and delete it -> releases hold with zero debit
	rec2 := reqJSON(t, env.handler, http.MethodPost, "/v1/videos", env.apiKey, nil, map[string]any{
		"model": "sora-2", "prompt": "Cancel me", "seconds": 6,
	})
	if rec2.Code != http.StatusCreated {
		t.Fatalf("create video 2: %d", rec2.Code)
	}
	var v2 gateway.VideoJob
	_ = json.Unmarshal(rec2.Body.Bytes(), &v2)

	delRec := reqJSON(t, env.handler, http.MethodDelete, "/v1/videos/"+v2.ID.String(), env.apiKey, nil, nil)
	if delRec.Code != http.StatusOK || !deletedJobs[v2.UpstreamJobID] {
		t.Fatalf("delete video 2 failed: %d %s", delRec.Code, delRec.Body.String())
	}
	if getDel := reqJSON(t, env.handler, http.MethodGet, "/v1/videos/"+v2.ID.String(), env.apiKey, nil, nil); getDel.Code != http.StatusNotFound {
		t.Fatalf("expected 404 after video delete, got %d", getDel.Code)
	}
	w3, _ := env.ledger.GetWallet(ctx, env.wsID, env.appID, env.userID)
	if w3.BalanceNanoUSD != w2.BalanceNanoUSD || w3.ReservedNanoUSD != 0 {
		t.Fatalf("expected delete to release hold without debit, got %+v", w3)
	}
	if err := env.ledger.ReconcileWallet(ctx, env.walletID); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
}

func TestIndependentToolMCPAndAgentContracts(t *testing.T) {
	env, _ := setupMediaGatewayEnv(t)
	ctx := context.Background()

	var (
		mu      sync.Mutex
		sawSig  string
		sawTS   string
		sawBody string
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		switch r.URL.Path {
		case "/tool/exec":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"result":"tool_ok"}`)
		case "/mcp":
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Mcp-Session-Id", "mcp-sess-99")
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"ok":true}}`)
		case "/agent/run":
			mu.Lock()
			sawSig = r.Header.Get("X-SoloAPI-Signature")
			sawTS = r.Header.Get("X-SoloAPI-Timestamp")
			sawBody = string(raw)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"output":"agent_done"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()

	// Tool
	tProv := createProvider(t, env, "t-prov", "http", upstream.URL, "sk-t")
	tCap := createCapability(t, env, map[string]any{"kind": "tool", "slug": "calc-tool", "name": "Calc", "unit_price_nano_usd": 10_000_000})
	createRoute(t, env, tCap, tProv, "", "/tool/exec", 10)

	// MCP
	mProv := createProvider(t, env, "m-prov", "mcp", upstream.URL, "sk-m")
	mCap := createCapability(t, env, map[string]any{"kind": "mcp", "slug": "git-mcp", "name": "Git MCP", "unit_price_nano_usd": 20_000_000})
	createRoute(t, env, mCap, mProv, "", "/mcp", 10)

	// Agent
	aProv := createProvider(t, env, "a-prov", "http", upstream.URL, "sk-a")
	aCap := createCapability(t, env, map[string]any{"kind": "agent", "slug": "code-agent", "name": "Code Agent", "unit_price_nano_usd": 30_000_000})
	createRoute(t, env, aCap, aProv, "", "/agent/run", 10)

	// Invoke Tool ($0.01)
	tr := reqJSON(t, env.handler, http.MethodPost, "/v1/tools/calc-tool/invoke", env.apiKey, nil, map[string]any{"expr": "2+2"})
	if tr.Code != http.StatusOK || !strings.Contains(tr.Body.String(), "tool_ok") {
		t.Fatalf("tool invoke: %d %s", tr.Code, tr.Body.String())
	}

	// MCP tools/list -> FREE ($0.00), preserves Mcp-Session-Id
	ml := reqJSON(t, env.handler, http.MethodPost, "/v1/mcp/git-mcp", env.apiKey, nil, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"})
	if ml.Code != http.StatusOK || ml.Header().Get("Mcp-Session-Id") != "mcp-sess-99" {
		t.Fatalf("mcp tools/list: %d sess=%s %s", ml.Code, ml.Header().Get("Mcp-Session-Id"), ml.Body.String())
	}
	// MCP tools/call -> $0.02
	mc := reqJSON(t, env.handler, http.MethodPost, "/v1/mcp/git-mcp", env.apiKey, nil, map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/call"})
	if mc.Code != http.StatusOK {
		t.Fatalf("mcp tools/call: %d %s", mc.Code, mc.Body.String())
	}

	// Invoke Agent ($0.03) and verify HMAC-SHA256 X-SoloAPI-Signature
	ar := reqJSON(t, env.handler, http.MethodPost, "/v1/agents/code-agent/invoke", env.apiKey, nil, map[string]any{"task": "audit"})
	if ar.Code != http.StatusOK || !strings.Contains(ar.Body.String(), "agent_done") {
		t.Fatalf("agent invoke: %d %s", ar.Code, ar.Body.String())
	}
	mu.Lock()
	mac := hmac.New(sha256.New, testMasterKey)
	mac.Write([]byte(sawTS))
	mac.Write([]byte("."))
	mac.Write([]byte(sawBody))
	wantSig := "v1=" + hex.EncodeToString(mac.Sum(nil))
	gotSig := sawSig
	mu.Unlock()
	if gotSig != wantSig || sawTS == "" {
		t.Fatalf("invalid agent HMAC signature: got %q want %q ts=%q", gotSig, wantSig, sawTS)
	}

	// Total spent = $0.01 (tool) + $0.00 (mcp list) + $0.02 (mcp call) + $0.03 (agent) = $0.06 (60_000_000)
	w, _ := env.ledger.GetWallet(ctx, env.wsID, env.appID, env.userID)
	if w.BalanceNanoUSD != 10*billing.NanoUSDPerUSD-60_000_000 || w.ReservedNanoUSD != 0 {
		t.Fatalf("expected $0.06 total spent across tool/mcp/agent, got %+v", w)
	}
	if err := env.ledger.ReconcileWallet(ctx, env.walletID); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
}

func TestMediaResponsesReportSettledChargeAndShortfall(t *testing.T) {
	env, _ := setupMediaGatewayEnv(t)
	ctx := context.Background()

	var (
		mu      sync.Mutex
		payload = `{"data":[{"b64_json":"aQ=="},{"b64_json":"ag=="}]}`
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		body := payload
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	}))
	defer upstream.Close()

	provID := createProvider(t, env, "metered-img-prov", "openai", upstream.URL, "sk-metered-img")
	capID := createCapability(t, env, map[string]any{
		"kind":                 "tool",
		"slug":                 "metered-img",
		"name":                 "Metered Image",
		"pricing_unit":         "image",
		"unit_price_nano_usd":  50_000_000, // $0.05 per image
		"procurement_nano_usd": 20_000_000,
	})
	createRoute(t, env, capID, provID, "metered-img-up", "", 10)

	// Two images at $0.05 each: the response reports the $0.10 settled debit and no shortfall.
	rec := reqJSON(t, env.handler, http.MethodPost, "/v1/images/generations", env.apiKey, nil, map[string]any{
		"model": "metered-img", "prompt": "two mountains", "n": 2,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("images/generations: %d %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("X-SoloAPI-Charge-Nano-USD"); got != "100000000" {
		t.Fatalf("X-SoloAPI-Charge-Nano-USD = %q, want 100000000", got)
	}
	if got := rec.Header().Get("X-SoloAPI-Undercollected-Nano-USD"); got != "" {
		t.Fatalf("unexpected X-SoloAPI-Undercollected-Nano-USD = %q on a fully covered debit", got)
	}
	w1, err := env.ledger.GetWallet(ctx, env.wsID, env.appID, env.userID)
	if err != nil {
		t.Fatal(err)
	}
	if w1.BalanceNanoUSD != 10*billing.NanoUSDPerUSD-100_000_000 {
		t.Fatalf("balance after covered image call = %d", w1.BalanceNanoUSD)
	}

	// The upstream returns 300 images for a request that reserved one. The wallet cannot
	// cover $15, so the settled debit is capped and the shortfall is reported.
	var many strings.Builder
	many.WriteString(`{"data":[`)
	for i := 0; i < 300; i++ {
		if i > 0 {
			many.WriteByte(',')
		}
		many.WriteString(`{"b64_json":"aQ=="}`)
	}
	many.WriteString(`]}`)
	mu.Lock()
	payload = many.String()
	mu.Unlock()

	short := reqJSON(t, env.handler, http.MethodPost, "/v1/images/generations", env.apiKey, nil, map[string]any{
		"model": "metered-img", "prompt": "too many images", "n": 1,
	})
	if short.Code != http.StatusOK {
		t.Fatalf("capped images/generations: %d %s", short.Code, short.Body.String())
	}
	charge, err := strconv.ParseInt(short.Header().Get("X-SoloAPI-Charge-Nano-USD"), 10, 64)
	if err != nil {
		t.Fatalf("missing or invalid charge header %q: %v", short.Header().Get("X-SoloAPI-Charge-Nano-USD"), err)
	}
	under, err := strconv.ParseInt(short.Header().Get("X-SoloAPI-Undercollected-Nano-USD"), 10, 64)
	if err != nil {
		t.Fatalf("missing or invalid undercollected header %q: %v", short.Header().Get("X-SoloAPI-Undercollected-Nano-USD"), err)
	}
	if charge <= 0 || under <= 0 || charge+under != 300*50_000_000 {
		t.Fatalf("charge=%d undercollected=%d, want positive values summing to %d", charge, under, 300*50_000_000)
	}
	w2, err := env.ledger.GetWallet(ctx, env.wsID, env.appID, env.userID)
	if err != nil {
		t.Fatal(err)
	}
	if w2.BalanceNanoUSD != w1.BalanceNanoUSD-charge || w2.ReservedNanoUSD != 0 {
		t.Fatalf("wallet after capped image call: balance=%d reserved=%d, want balance=%d reserved=0", w2.BalanceNanoUSD, w2.ReservedNanoUSD, w1.BalanceNanoUSD-charge)
	}
}

func TestMediaCostKnownTracksProcurementPricing(t *testing.T) {
	env, _ := setupMediaGatewayEnv(t)
	ctx := context.Background()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[{"b64_json":"aQ=="}]}`)
	}))
	defer upstream.Close()

	provID := createProvider(t, env, "img-ck-prov", "openai", upstream.URL, "sk-img-ck")
	for _, tc := range []struct {
		slug     string
		procNano int64
	}{
		{"img-unpriced", 0},
		{"img-priced", 20_000_000},
	} {
		payload := map[string]any{
			"kind": "tool", "slug": tc.slug, "name": tc.slug,
			"pricing_unit": "image", "unit_price_nano_usd": 50_000_000,
		}
		if tc.procNano > 0 {
			payload["procurement_nano_usd"] = tc.procNano
		}
		capID := createCapability(t, env, payload)
		createRoute(t, env, capID, provID, "img-up", "", 10)
	}

	for _, tc := range []struct{ slug, reqID string }{
		{"img-unpriced", "img-req-unpriced"},
		{"img-priced", "img-req-priced"},
	} {
		rec := reqJSON(t, env.handler, http.MethodPost, "/v1/images/generations", env.apiKey, map[string]string{"X-Request-Id": tc.reqID}, map[string]any{
			"model": tc.slug, "prompt": "test",
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", tc.slug, rec.Code, rec.Body.String())
		}
	}

	logCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	env.logger.Close(logCtx)

	var known bool
	var cost int64
	if err := env.pool.QueryRow(ctx, `SELECT cost_known, cost_nano_usd FROM request_logs WHERE request_id = $1`, "img-req-unpriced").Scan(&known, &cost); err != nil {
		t.Fatalf("query unpriced log: %v", err)
	}
	if known || cost != 0 {
		t.Fatalf("expected image capability without procurement price to log unknown cost, got known=%v cost=%d", known, cost)
	}
	if err := env.pool.QueryRow(ctx, `SELECT cost_known, cost_nano_usd FROM request_logs WHERE request_id = $1`, "img-req-priced").Scan(&known, &cost); err != nil {
		t.Fatalf("query priced log: %v", err)
	}
	if !known || cost != 20_000_000 {
		t.Fatalf("expected priced image capability to log known cost 20000000, got known=%v cost=%d", known, cost)
	}
}

func TestMessagesUpgradePreservesOnlySupportedRoutes(t *testing.T) {
	env, _ := setupMediaGatewayEnv(t)
	ctx := context.Background()
	for _, proto := range []string{"anthropic", "anthropic_messages", "messages"} {
		rec := reqJSON(t, env.handler, http.MethodPost, "/api/v1/providers", env.sessToken, nil, map[string]any{"slug": "legacy", "name": "Legacy", "protocol": proto, "base_url": "https://unused.example"})
		if rec.Code != 400 {
			t.Fatalf("provider %s: %d", proto, rec.Code)
		}
	}
	tx, err := env.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	_, err = tx.Exec(ctx, `
 CREATE TEMP TABLE providers (id int, protocol text, config jsonb, is_enabled boolean DEFAULT true);
 CREATE TEMP TABLE capability_routes (provider_id int, upstream_protocol text, upstream_path text, is_enabled boolean DEFAULT true);
 INSERT INTO providers(id,protocol,config) VALUES (1,'anthropic','{}'),(2,'openai','{"detected_protocols":["anthropic_messages","openai_chat"]}');
 INSERT INTO capability_routes(provider_id,upstream_protocol,upstream_path) VALUES
 (1,'auto',''),(2,'anthropic_messages',''),(2,'auto','/v1/messages'),(2,'openai_chat',''),(2,'openai_responses','');
 `)
	if err != nil {
		t.Fatal(err)
	}
	sql, err := migrations.FS.ReadFile("0018_retire_messages.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(ctx, string(sql)); err != nil {
		t.Fatal(err)
	}
	var ok bool
	err = tx.QueryRow(ctx, `SELECT count(*)=5 AND bool_and(is_enabled = (upstream_protocol IN ('openai_chat','openai_responses')))
 AND (SELECT bool_and(is_enabled = (id=2) AND config = CASE WHEN id=2 THEN '{"detected_protocols":["openai_chat"]}'::jsonb ELSE '{}'::jsonb END) FROM providers)
 FROM capability_routes`).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("retirement state: %t, %v", ok, err)
	}
	if _, err = tx.Exec(ctx, `UPDATE capability_routes SET is_enabled=true WHERE upstream_protocol='anthropic_messages'`); err == nil {
		t.Fatal("retired route re-enabled")
	}
}

func TestSplitCatalogAndInvocation(t *testing.T) {
	env, _ := setupMediaGatewayEnv(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/lookup":
			if r.Method != "GET" || r.URL.Query().Get("q") != "a & b" || r.URL.Query().Get("n") != "10000000000000001" || r.Header.Get("Mcp-Session-Id") != "" || r.Header.Get("X-SoloAPI-Signature") == "" {
				t.Error("invalid GET tool request")
			}
		case "/stream":
			if r.Method != "POST" || r.Header.Get("Mcp-Session-Id") != "test-session" || r.Header.Get("Mcp-Protocol-Version") != "test-version" || !strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
				t.Error("MCP negotiation failed")
			}
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, "data: {}\n\n")
		default:
			t.Error("unexpected route")
		}
	}))
	defer upstream.Close()
	prov := createProvider(t, env, "split", "http", upstream.URL, "")
	tool := createCapability(t, env, map[string]any{"kind": "tool", "name": "Lookup", "slug": "lookup"})
	createRoute(t, env, tool, prov, "", "/lookup", 10)
	mcp := createCapability(t, env, map[string]any{"kind": "mcp", "name": "Stream", "slug": "stream"})
	createRoute(t, env, mcp, prov, "", "/stream", 10)
	model := createCapability(t, env, map[string]any{"kind": "model", "name": "Model", "slug": "model-only"})
	createRoute(t, env, model, prov, "model-only", "", 10)
	for _, prefix := range []string{"/api/v1/", "/api/v1/portal/"} {
		for _, kind := range []string{"model", "non_model"} {
			rec := reqJSON(t, env.handler, "GET", prefix+"capabilities?kind="+kind, env.sessToken, nil, nil)
			if rec.Code != 200 || strings.Contains(rec.Body.String(), "model-only") != (kind == "model") || strings.Contains(rec.Body.String(), "lookup") != (kind == "non_model") {
				t.Fatalf("mixed catalog %s%s status %d", prefix, kind, rec.Code)
			}
		}
	}
	for _, tc := range []struct {
		id, method string
		ok         bool
	}{{tool, "TRACE", false}, {model, "GET", false}, {tool, "GET", true}} {
		rec := reqJSON(t, env.handler, "PATCH", "/api/v1/capabilities/"+tc.id, env.sessToken, nil, map[string]any{"http_method": tc.method})
		if (rec.Code == 200) != tc.ok {
			t.Fatalf("method %s: %d", tc.method, rec.Code)
		}
	}
	for _, slug := range []string{"lookup", "stream"} {
		rec := reqJSON(t, env.handler, "POST", "/v1/images/generations", env.apiKey, nil, map[string]any{"model": slug, "prompt": "x"})
		if rec.Code != 404 {
			t.Fatalf("media endpoint accepted %s: %d", slug, rec.Code)
		}
	}
	hdr := map[string]string{"Mcp-Session-Id": "test-session", "Mcp-Protocol-Version": "test-version"}
	for _, tc := range []struct {
		path   string
		body   any
		status int
	}{
		{"/v1/tools/lookup/invoke", map[string]any{"q": "a & b", "n": int64(10000000000000001)}, 200},
		{"/v1/tools/lookup/invoke", map[string]any{"q": []string{"bad"}}, 400},
		{"/v1/mcp/stream", map[string]any{"input": "invalid"}, 400},
		{"/v1/mcp/stream", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"}, 200},
	} {
		rec := reqJSON(t, env.handler, "POST", tc.path, env.apiKey, hdr, tc.body)
		if rec.Code != tc.status {
			t.Fatalf("%s: got %d expected %d", tc.path, rec.Code, tc.status)
		}
		if tc.path == "/v1/mcp/stream" && tc.status == 200 && (!rec.Flushed || rec.Body.String() != "data: {}\n\n") {
			t.Error("MCP event not flushed")
		}
	}
}

func TestCreateWithInitialUpstream(t *testing.T) {
	env, _ := setupMediaGatewayEnv(t)
	key := uuid.NewString()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.EscapedPath() {
		case "/custom%2Fpath/mcp/":
			if r.Header.Get("Authorization") != "Bearer "+key || r.Method != "POST" || !strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
				t.Error("missing MCP auth or negotiation")
			}
		case "/lookup":
			if r.Method != "GET" || r.URL.Query().Get("term") != "example" {
				t.Error("wrong tool request")
			}
		case "/run":
			if r.Method != "POST" || r.Header.Get("X-SoloAPI-Signature") == "" {
				t.Error("missing agent signature")
			}
		default:
			t.Error("unexpected upstream path")
		}
		io.WriteString(w, `{"ok":true}`)
	}))
	defer upstream.Close()
	prov := createProvider(t, env, "shared", "http", upstream.URL, "")
	for _, tc := range []struct {
		kind, slug, endpoint string
		upstream, payload    map[string]any
	}{
		{"mcp", "direct-server", "/v1/mcp/direct-server", map[string]any{"url": upstream.URL + "/custom%2Fpath/mcp/", "api_key": key}, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"}},
		{"tool", "direct-tool", "/v1/tools/direct-tool/invoke", map[string]any{"url": upstream.URL + "/lookup"}, map[string]any{"term": "example"}},
		{"agent", "shared-agent", "/v1/agents/shared-agent/invoke", map[string]any{"provider_id": prov, "path": "/run"}, map[string]any{"task": "example"}},
	} {
		body := map[string]any{"slug": tc.slug, "kind": tc.kind, "name": tc.slug, "upstream": tc.upstream}
		if tc.kind == "tool" {
			body["metadata"] = map[string]string{"http_method": "GET"}
		}
		rec := reqJSON(t, env.handler, "POST", "/api/v1/capabilities", env.sessToken, nil, body)
		if rec.Code != 201 || strings.Contains(rec.Body.String(), key) {
			t.Fatalf("unexpected %s creation response (%d)", tc.kind, rec.Code)
		}
		rec = reqJSON(t, env.handler, "POST", tc.endpoint, env.apiKey, nil, tc.payload)
		if rec.Code != 200 {
			t.Fatalf("%s invocation: %d", tc.kind, rec.Code)
		}
	}
	var serverID string
	if err := env.pool.QueryRow(context.Background(), `SELECT id FROM providers WHERE workspace_id=$1 AND protocol='mcp' AND base_url=$2`, env.wsID, upstream.URL+"/custom%2Fpath/mcp/").Scan(&serverID); err != nil {
		t.Fatal(err)
	}
	createCapability(t, env, map[string]any{"slug": "reuse-server", "name": "Reuse", "kind": "mcp", "upstream": map[string]any{"provider_id": serverID}})
	reused := reqJSON(t, env.handler, "POST", "/v1/mcp/reuse-server", env.apiKey, nil, map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/list"})
	if reused.Code != 200 {
		t.Fatal("reusing MCP server failed")
	}
	for _, path := range []string{"/api/v1/portal/capabilities", "/api/v1/providers", "/api/v1/capabilities"} {
		rec := reqJSON(t, env.handler, "GET", path, env.sessToken, nil, nil)
		if rec.Code != 200 || strings.Contains(rec.Body.String(), key) {
			t.Fatal("credential disclosure or catalog unavailable")
		}
	}
	for _, bad := range []map[string]any{{"url": "invalid"}, {"url": "file:///invalid"}, {"url": "https://user@example.org/mcp"}, {"provider_id": uuid.NewString()}, {"provider_id": prov, "url": upstream.URL}, {"url": upstream.URL + "/v1/messages"}, {"url": upstream.URL + "/mcp", "api_key": "invalid\nheader"}} {
		rec := reqJSON(t, env.handler, "POST", "/api/v1/capabilities", env.sessToken, nil, map[string]any{"kind": "mcp", "slug": "rollback", "name": "rollback", "upstream": bad})
		if rec.Code != 400 {
			t.Fatalf("invalid binding: %d", rec.Code)
		}
		var clean bool
		if err := env.pool.QueryRow(context.Background(), `SELECT NOT EXISTS (SELECT 1 FROM capabilities WHERE slug='rollback') AND NOT EXISTS (SELECT 1 FROM providers WHERE name LIKE 'rollback%')`).Scan(&clean); err != nil || !clean {
			t.Fatal("partial creation after invalid binding")
		}
	}
}

func TestCatalogTool(t *testing.T) {
	env, _ := setupMediaGatewayEnv(t)
	key := uuid.NewString()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/mcp" || r.Header.Get("Authorization") != "Bearer "+key {
			t.Error("incorrect endpoint or auth")
		}
		var msg struct {
			Method string
			Params struct {
				Name      string
				Arguments map[string]string
			}
		}
		json.NewDecoder(r.Body).Decode(&msg)
		switch msg.Method {
		case "initialize":
			io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-11-25","capabilities":{"tools":{}}}}`)
		case "notifications/initialized":
			w.WriteHeader(202)
		case "tools/list":
			io.WriteString(w, `{"jsonrpc":"2.0","id":2,"result":{"tools":[{"name":"lookup"}]}}`)
		case "tools/call":
			if msg.Params.Name != "lookup" || msg.Params.Arguments["name"] != "other" {
				t.Error("tool name not pinned")
			}
			io.WriteString(w, `{"jsonrpc":"2.0","id":2,"result":{"content":[{"type":"text","text":"done"}]}}`)
		default:
			t.Error("unexpected method")
		}
	}))
	defer upstream.Close()
	id := createProvider(t, env, "catalog", "mcp", upstream.URL+"/mcp", key)
	rec := reqJSON(t, env.handler, "POST", "/api/v1/providers/"+id+"/test", env.sessToken, nil, nil)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "mcp:lookup") {
		t.Fatalf("probe failed %d", rec.Code)
	}
	for _, name := range []string{"other", "lookup"} {
		rec = reqJSON(t, env.handler, "POST", "/api/v1/capabilities", env.sessToken, nil, map[string]any{"kind": "tool", "slug": "find", "name": "find", "upstream": map[string]string{"provider_id": id, "service_id": "mcp:" + name}})
		if (name == "lookup") != (rec.Code == 201) {
			t.Fatalf("unexpected bind %d", rec.Code)
		}
	}
	rec = reqJSON(t, env.handler, "POST", "/v1/tools/find/invoke", env.apiKey, nil, map[string]string{"name": "other"})
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "done") {
		t.Fatalf("invoke failed %d", rec.Code)
	}
}
