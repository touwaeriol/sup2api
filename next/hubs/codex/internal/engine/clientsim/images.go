package clientsim

import (
	"cmp"
	"context"
	"net/http"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/persona"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/simstate"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/wiredisguise"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/platforms"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

const (
	// DefaultImageModel is IMAGE_MODEL in codex-rs/ext/image-generation/src/tool.rs.
	DefaultImageModel = "gpt-image-2"
	// MaxEditImages is MAX_EDIT_IMAGES in codex-rs/ext/image-generation/src/tool.rs.
	MaxEditImages = 5
)

type codexImageRef struct {
	ImageURL string `json:"image_url,omitempty"`
	FileID   string `json:"file_id,omitempty"`
}

// codexImageGenWire matches codex-api/src/images.rs ImageGenerationRequest field order.
type codexImageGenWire struct {
	Prompt          string  `json:"prompt"`
	OutputFormat    string  `json:"output_format,omitempty"`
	FrameCount      *uint32 `json:"frame_count,omitempty"`
	FrameDurationMs *uint32 `json:"frame_duration_ms,omitempty"`
	Background      string  `json:"background,omitempty"`
	Model           string  `json:"model"`
	N               *uint64 `json:"n,omitempty"`
	Quality         string  `json:"quality,omitempty"`
	Size            string  `json:"size,omitempty"`
}

// codexImageEditWire matches codex-api/src/images.rs ImageEditRequest field order.
type codexImageEditWire struct {
	Images []codexImageRef `json:"images"`
	codexImageGenWire
}

// ImagesURL returns the native ChatGPT Codex image generation or edit URL.
func (s *Simulator) ImagesURL(isEdit bool) string {
	if isEdit {
		return s.ep.ChatGPT + "/backend-api/codex/images/edits"
	}
	return s.ep.ChatGPT + "/backend-api/codex/images/generations"
}

// IsImagesEditRequest reports whether req targets the images_edits endpoint.
func IsImagesEditRequest(req *pluginv1.ExecuteRequest) bool {
	if req == nil || req.GetMeta() == nil {
		return false
	}
	meta := req.GetMeta()
	if meta.GetUpstreamEndpoint() == platforms.EndpointImagesEdits {
		return true
	}
	ep := strings.ToLower(strings.TrimSpace(meta.GetEndpoint()))
	return ep == platforms.EndpointImagesEdits || strings.HasSuffix(ep, "/images/edits")
}

// SimulateImagesUpstream shapes an official codex-rs 0.180.0 native image generation
// or image edit POST /backend-api/codex/images/{generations,edits} request.
func (s *Simulator) SimulateImagesUpstream(ctx context.Context, req UpstreamInput) (*pluginsdk.Upstream, error) {
	nowMs := s.now().UnixMilli()
	settings := s.settings()
	accountID := req.AccountID
	if accountID == 0 && req.Account != nil {
		accountID = req.Account.GetId()
	}
	apiKeyID := req.ApiKeyID
	var userID int64
	var reqModel string
	if req.Request != nil {
		meta := req.Request.GetMeta()
		if apiKeyID == 0 {
			apiKeyID = meta.GetApiKeyId()
		}
		userID = meta.GetUserId()
		reqModel = pluginsdk.RequestModel(req.Request)
	}
	inboundHeaders, rawBody := resolveInboundHeadersAndBody(req)
	isEdit := IsImagesEditRequest(req.Request)
	shapedBody, resolvedModel, refSource, err := ShapeCodexImageBody(rawBody, isEdit, cmp.Or(strings.TrimSpace(req.UpstreamModel), reqModel))
	if err != nil {
		return nil, err
	}

	agent := req.Credentials.ResolveAgent(settings)
	telemetryOn := settings.EffectiveTelemetryEnabled()
	ids := deriveDeterministicImageIdentity(accountID, userID, apiKeyID, req.Credentials.InstallationID, agent, !telemetryOn, rawBody, nowMs)
	targetURL := cmp.Or(strings.TrimSpace(req.TargetURL), s.ImagesURL(isEdit))

	var cookieHeader, obsHeader, routingOverride, chatModel string
	if svc := s.svc.Load(); svc != nil && s.Host() != nil && accountID > 0 {
		proxyURL := FormatAccountProxyURL(req.Account)
		cookieHeader, _ = svc.CookieHeaderForAccount(ctx, accountID, proxyURL, targetURL)
		routingOverride = svc.AccountRoutingOverride(accountID)
		chatModel = svc.LatestSessionChatModel(accountID, agent.UserAgent, agent.Originator, req.Credentials.PinUserAgentVersion)
		var matchedModel string
		ids, matchedModel = reuseMainConversationImageLineage(ctx, svc.State(), accountID, userID, apiKeyID, inboundHeaders, rawBody, ids, nowMs)
		if matchedModel != "" {
			chatModel = matchedModel
		}
		obsHeader = (simstate.ObsContext{
			AccountID:       accountID,
			ProxyFP:         codexprim.ProxyFingerprint(proxyURL),
			ThreadID:        ids.ThreadID,
			LogicalThreadID: ids.ThreadID,
			TurnID:          ids.TurnID,
			RequestKind:     "images",
			AuxHelper:       true,
		}).Encode()
		turnAuth := buildTurnAuthInput(req.Account, req.Credentials, agent, ids.InstallationID)
		if telemetryOn && turnAuth.AccessToken != "" {
			svc.TouchAccountOnRequest(
				ctx, accountID, turnAuth.AccessToken, turnAuth.ChatGPTAccountID, turnAuth.InstallationID,
				turnAuth.PlanType, proxyURL, agent.UserAgent, agent.Originator, turnAuth.FedRAMP, turnAuth.PinUserAgentVersion, false,
			)
			if isEdit && refSource != "" {
				svc.RecordImageGenEditCall(accountID, turnAuth, refSource)
			}
		}
	}

	hdrTurnMeta := wiredisguise.BuildImageTurnMetadataHeader(ids, agent, chatModel)
	hdrs := wiredisguise.BuildImagesHeaders(buildHeaderAuth(req.Credentials, routingOverride), agent, ids.TurnID, hdrTurnMeta, cookieHeader, obsHeader)
	if req.Request != nil && req.Request.GetMeta().GetStream() {
		eventName := "image_generation.completed"
		if isEdit {
			eventName = "image_edit.completed"
		}
		hdrs[wiredisguise.ImageStreamHeader] = eventName
	}
	return newDisguisedUpstream(http.MethodPost, targetURL, hdrs, shapedBody, resolvedModel), nil
}

func deriveDeterministicImageIdentity(
	accID, userID, apiKeyID int64,
	instID string,
	agent persona.Agent,
	telemetryDisabled bool,
	rawBody []byte,
	nowMs int64,
) wiredisguise.TurnIdentity {
	salt, baseInstID := wiredisguise.AccountFixedSalt(accID, instID)
	sb, expSB := wiredisguise.SandboxForUserAgent(agent.UserAgent)
	seed := codexprim.ShortSHA256Hex(string(rawBody), 16)
	thrTs, ctxTs, turnTs := wiredisguise.DeterministicTurnTimestamps(salt, "img:"+seed, 0, nowMs)
	threadID := wiredisguise.SaltedEntityUUIDv7ForCaller(salt, userID, apiKeyID, "img_thr:"+seed, thrTs, nowMs)
	ctxWinID := wiredisguise.SaltedEntityUUIDv7ForCaller(salt, userID, apiKeyID, "img_ctx:"+threadID, ctxTs, nowMs)
	turnID := wiredisguise.SaltedEntityUUIDv7ForCaller(salt, userID, apiKeyID, "img_turn:"+seed, turnTs, nowMs)
	return wiredisguise.TurnIdentity{
		TurnSaltingSpec: wiredisguise.TurnSaltingSpec{
			Salt: salt, UserID: userID, ApiKeyID: apiKeyID, NowMs: nowMs, TurnTimestampMs: turnTs,
			HasExplicitClientTurn: true, TelemetryDisabled: telemetryDisabled,
			Originator: agent.Originator, LogicalThreadID: threadID,
			Sandbox: sb, ExplicitSandbox: expSB,
		},
		TurnLineageSpec: wiredisguise.TurnLineageSpec{
			InstallationID: baseInstID, SessionID: threadID, HeaderSessionID: threadID,
			ThreadID: threadID, TurnID: turnID, SaltedRootTurn: turnID,
			WindowNumber: 0, WindowID: threadID + ":0",
			ContextWindowID: ctxWinID, PromptCacheKey: threadID,
		},
	}
}
