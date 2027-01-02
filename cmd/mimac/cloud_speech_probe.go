// [INPUT] Current cloud modal draft, endpoint-scoped credentials and live adapter probe policy.
// [OUTPUT] Single-use, generation-bound checks and credential-free footer feedback.
// [POS] Host-owned configuration check. Adapters implement the wire protocols. Update CLAUDE.md.
package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"mimac.local/mimac/internal/adapters/openaispeech"
	"mimac.local/mimac/internal/adapters/qwenlive"
	"mimac.local/mimac/internal/adapters/volcasr"
	"mimac.local/mimac/internal/platform/secretstore"
	"mimac.local/mimac/internal/privacy"
	"mimac.local/mimac/internal/voicetools"
)

const cloudSpeechProbeTimeout = 8 * time.Second

// Only the main thread creates, invalidates and consumes these tokens.
// The account identifies the endpoint and protocol, never the credential.
type catalogRequestToken struct {
	editInstance  uint64
	endpoint      catalogEndpoint
	credentialGen uint64
	requestSeq    uint64
}

type catalogEndpoint struct {
	provider, account, resource string
}

func (c cloudSpeechSelection) catalogEndpoint() catalogEndpoint {
	if c.provider == seedProvider {
		return catalogEndpoint{c.provider.key, volcASRAccount(c.seed), c.seed.ResourceID}
	}
	return catalogEndpoint{provider: c.provider.key, account: openAISpeechAccount(c.batch)}
}

func (d *openAISpeechSettingsDraft) catalogToken() catalogRequestToken {
	return catalogRequestToken{d.editInstance, d.editing.catalogEndpoint(), d.credentialGen, d.requestSeq}
}

type cloudSpeechProbe struct {
	token  catalogRequestToken
	cancel context.CancelFunc
}

func (s *shell) startCloudSpeechProbe(draft *openAISpeechSettingsDraft, run func(context.Context, cloudSpeechSelection, string) error, post func(func())) {
	if s.closing || draft == nil || s.openAISpeechDraft != draft || draft.probe != nil {
		return
	}

	selection, _, value, err := draft.validatedSelection()
	if err != nil {
		draft.setProbeResult(err, 0)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), cloudSpeechProbeTimeout)
	draft.requestSeq++
	token := draft.catalogToken()
	probe := &cloudSpeechProbe{cancel: cancel, token: token}
	draft.probe, draft.probeStatus, draft.probeFailed = probe, "", false
	go func() {
		start := time.Now()
		err := run(ctx, selection, value)
		elapsed := time.Since(start)
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		cancel()
		post(func() {
			if s.closing || s.openAISpeechDraft != draft || !draft.consumeProbe(token) {
				return
			}
			draft.setProbeResult(err, elapsed)
			s.invalidateSettingsModal()
		})
	}()
}

func (s *shell) testCloudSpeechConnection(draft *openAISpeechSettingsDraft) {
	s.startCloudSpeechProbe(draft, runCloudSpeechProbe, mygo.RunOnMain)
}

func (d *openAISpeechSettingsDraft) consumeProbe(token catalogRequestToken) bool {
	if d.probe == nil || d.probe.token != token || token != d.catalogToken() {
		return false
	}
	d.probe = nil
	return true
}

func (d *openAISpeechSettingsDraft) resetProbe() {
	d.requestSeq++
	if d.probe != nil {
		d.probe.cancel()
		d.probe = nil
	}
	d.probeStatus, d.probeFailed = "", false
}

func (d *openAISpeechSettingsDraft) probeFeedback(stored bool) (text string, failed, succeeded bool) {
	switch {
	case d.probe != nil:
		return "正在测试…", false, false
	case d.probeStatus != "":
		return d.probeStatus, d.probeFailed, !d.probeFailed
	case stored:
		return "已存入钥匙串", false, false
	default:
		return "", false, false
	}
}

func runCloudSpeechProbe(ctx context.Context, selection cloudSpeechSelection, value string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// Avoid credential reads on denial. Both adapters check the live host
	// policy again immediately before handing off the request or dial.
	if err := privacy.CurrentPolicy(nil).Check(privacy.PurposeCatalogProbe, privacy.PhaseUserInitiated); err != nil {
		return err
	}
	if selection.provider == seedProvider {
		cfg := selection.seed
		var credentials volcasr.Credentials
		if value == "" {
			store, err := volcASRSecretStore()
			if err != nil {
				return err
			}
			credentials, err = readVolcASRCredentials(store, cfg)
			if err != nil {
				return err
			}
		} else if cfg.AuthMode == volcasr.AuthAPIKey {
			credentials.APIKey = value
		} else {
			credentials.AppID, credentials.AccessToken, _ = strings.Cut(value, "\n")
		}
		return volcasr.TestConnection(ctx, cfg, credentials)
	}

	cfg := selection.batch
	if value == "" {
		store, err := openAISpeechSecretStore()
		if err != nil {
			return err
		}
		cfg, err = withProviderCredential(store, cfg, selection.provider)
		if err != nil {
			return err
		}
	} else {
		cfg.APIKey = value
	}
	if selection.provider.qwenStream() {
		if cfg.Protocol != selection.provider.protocol {
			return openaispeech.ErrInvalidConfig
		}
		return qwenlive.Probe(ctx, cfg.QwenStreamConfig(), qwenlive.Credentials{APIKey: cfg.APIKey})
	}
	client, err := openaispeech.NewClient(cfg)
	if err != nil {
		return err
	}
	return client.TestConnection(ctx)
}

func (d *openAISpeechSettingsDraft) setProbeResult(err error, elapsed time.Duration) {
	d.probeFailed = err != nil
	switch {
	case err == nil:
		format := "连接成功 · %d ms"
		if d.editing.provider.qwenStream() {
			format = "握手成功 · %d ms"
		}
		d.probeStatus = fmt.Sprintf(format, max(1, elapsed.Milliseconds()))
	case errors.Is(err, privacy.ErrLocalOnlyBlocked):
		d.probeStatus = "严格本地模式已阻止云端连接测试"
	case errors.Is(err, privacy.ErrEgressDenied):
		d.probeStatus = "未授权云端连接测试"
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, voicetools.ErrProbeTimeout):
		d.probeStatus = "连接超时，请检查网络或接口地址"
	case errors.Is(err, voicetools.ErrProbeAuthentication):
		d.probeStatus = "鉴权失败，请检查凭据和供应商权限"
	case errors.Is(err, volcasr.ErrCredentials), errors.Is(err, errCloudSpeechCredentialWrite):
		d.probeStatus = "请输入有效的 API 密钥或应用凭据"
	case errors.Is(err, secretstore.ErrNotFound), errors.Is(err, errOpenAISpeechKeyMissing):
		d.probeStatus = "缺少此接口的凭据"
	case errors.Is(err, errOpenAISpeechKeychain), errors.Is(err, errVolcASRKeychain), errors.Is(err, secretstore.ErrUnsupported):
		d.probeStatus = "无法读取钥匙串中的凭据"
	case errors.Is(err, voicetools.ErrProbeModel):
		d.probeStatus = "模型或计费资源不可用，请检查供应商配置"
	case errors.Is(err, voicetools.ErrProbeEndpoint), errors.Is(err, openaispeech.ErrInvalidConfig), errors.Is(err, volcasr.ErrConfig):
		d.probeStatus = "请检查接口地址和模型设置"
	case errors.Is(err, voicetools.ErrProbeNetwork):
		d.probeStatus = "无法连接供应商，请检查网络"
	case errors.Is(err, voicetools.ErrProbeRateLimit):
		d.probeStatus = "供应商已限流或额度不足"
	case errors.Is(err, voicetools.ErrProbeServer):
		d.probeStatus = "供应商暂时不可用"
	case errors.Is(err, voicetools.ErrProbeProtocol):
		d.probeStatus = "供应商返回了无法识别的响应"
	default:
		d.probeStatus = "连接测试失败，请检查供应商设置"
	}
}
