// [INPUT]: 显式选择的固定云端、本机或自定义推理端点，以及可选 API Key。
// [OUTPUT]: 只读模型目录，不发送正文，不加载、下载或启动模型。
// [POS]: 复用 textpolish 的端点校验、连接 pinning、上下文和出口门。
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md

package textpolish

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"mimac.local/mimac/internal/privacy"
)

const (
	catalogValidationModel = "catalog-validation"
	catalogPageSize        = 100
	catalogPageLimit       = 12
	catalogCloudBodyLimit  = 2 << 20
	catalogLocalBodyLimit  = 1 << 20
	catalogHelloBodyLimit  = 64 << 10
	catalogTimeout         = 8 * time.Second
	magpieCatalogClient    = "magpie-mimac"
)

var (
	ErrInvalidModelCatalog     = errors.New("invalid_model_catalog")
	ErrModelCatalogUnavailable = errors.New("model_catalog_unavailable")
	ErrMagpieIdentity          = errors.New("magpie_identity_rejected")
)

// ModelOption is a validated model ID with a safe display name.
type ModelOption struct {
	ID   string
	Name string
}

type modelCatalogKind uint8

const (
	catalogOpenAI modelCatalogKind = iota + 1
	catalogAnthropic
	catalogGemini
	catalogDeepSeek
	catalogOpenRouter
	catalogOllama
	catalogLMStudio
	catalogMagpie
)

type modelCatalogRoute struct {
	kind     modelCatalogKind
	endpoint *url.URL
	local    bool
}

// LoadModels performs an explicit, read-only GET of a provider's model
// directory. It does not send the selected model or any prompt text.
func LoadModels(ctx context.Context, cfg Config) ([]ModelOption, error) {
	return loadModelsWithTransport(ctx, cfg, nil)
}

// loadModelsWithTransport keeps catalog tests entirely on a simulated
// RoundTripper. Production passes nil and uses the validated Client transport.
func loadModelsWithTransport(ctx context.Context, cfg Config, replacement http.RoundTripper) ([]ModelOption, error) {
	if ctx == nil {
		return nil, errConfig
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	route, err := buildModelCatalogRoute(cfg)
	if err != nil {
		return nil, err
	}
	if cfg.Model != "" && !validCustomModel(cfg.Model, cfg.CustomProtocol) {
		return nil, errConfig
	}
	if route.local {
		if cfg.APIKey != "" && !validCatalogAPIKey(cfg.APIKey) {
			return nil, errConfig
		}
		if route.kind != catalogLMStudio && cfg.APIKey != "" {
			return nil, errConfig
		}
	} else if !validCatalogAPIKey(cfg.APIKey) {
		return nil, ErrCredential
	}

	validation := cfg
	validation.Model = catalogValidationModel
	validation.Stream = false
	validation.CompactLocalPrompt = false
	client, err := NewClient(validation)
	if err != nil {
		return nil, err
	}
	base := http.RoundTripper(client.transport)
	if replacement != nil {
		base = replacement
	}

	ctx, cancel := context.WithTimeout(ctx, catalogTimeout)
	defer cancel()
	if route.kind == catalogMagpie {
		if err := client.checkMagpieWithTransport(ctx, base); err != nil {
			return nil, err
		}
	}
	var gate *privacy.GuardedTransport
	if !route.local {
		gate = &privacy.GuardedTransport{
			Base:    base,
			Policy:  func() privacy.EgressPolicy { return privacy.CurrentPolicy(cfg.Policy) },
			Purpose: privacy.PurposeCatalogProbe,
			Phase:   privacy.PhaseUserInitiated,
		}
	}

	seen := make(map[string]struct{})
	models := make([]ModelOption, 0)
	var cursor string
	offset := 0
	cursors := make(map[string]struct{})
	for page := 0; page < catalogPageLimit; page++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		target := *route.endpoint
		query := url.Values{}
		switch {
		case route.kind == catalogGemini:
			query.Set("pageSize", itoa(catalogPageSize))
			if cursor != "" {
				query.Set("pageToken", cursor)
			}
		case route.kind == catalogAnthropic:
			query.Set("limit", itoa(catalogPageSize))
			if cursor != "" {
				query.Set("after_id", cursor)
			}
		case route.kind == catalogOpenRouter:
			query.Set("limit", itoa(catalogPageSize))
			query.Set("offset", itoa(offset))
		}
		target.RawQuery = query.Encode()
		request, err := catalogRequest(ctx, target.String(), route.kind, cfg.APIKey)
		if err != nil {
			return nil, err
		}
		status, data, err := catalogRoundTrip(request, base, gate, catalogBodyLimit(route.local))
		if err != nil {
			return nil, err
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := catalogStatusError(status); err != nil {
			return nil, err
		}
		entries, next, err := decodeModelCatalog(data, route.kind, offset)
		if err != nil {
			return nil, err
		}
		for _, model := range entries {
			if _, duplicate := seen[model.ID]; duplicate {
				continue
			}
			seen[model.ID] = struct{}{}
			models = append(models, model)
		}
		switch next.kind {
		case catalogDone:
			return models, nil
		case catalogToken:
			if next.token == "" || len(next.token) > 2048 || !utf8.ValidString(next.token) {
				return nil, ErrInvalidModelCatalog
			}
			if _, repeated := cursors[next.token]; repeated {
				return nil, ErrInvalidModelCatalog
			}
			cursors[next.token] = struct{}{}
			cursor = next.token
		case catalogOffset:
			if next.value <= offset {
				return nil, ErrInvalidModelCatalog
			}
			offset = next.value
		default:
			return nil, ErrInvalidModelCatalog
		}
	}
	return nil, ErrInvalidModelCatalog
}

func buildModelCatalogRoute(cfg Config) (modelCatalogRoute, error) {
	kind := modelCatalogKind(0)
	switch cfg.CustomProtocol {
	case "":
		switch cfg.Endpoint {
		case openAIResponsesEndpoint:
			kind = catalogOpenAI
		case anthropicMessagesEndpoint:
			kind = catalogAnthropic
		case geminiChatEndpoint:
			kind = catalogGemini
		case deepSeekChatEndpoint:
			kind = catalogDeepSeek
		case openRouterChatEndpoint:
			kind = catalogOpenRouter
		default:
			return modelCatalogRoute{}, errConfig
		}
	case "ollama":
		kind = catalogOllama
	case "lmStudio":
		kind = catalogLMStudio
	case "magpie":
		kind = catalogMagpie
	default:
		return modelCatalogRoute{}, errConfig
	}

	u, err := url.Parse(cfg.Endpoint)
	if err != nil {
		return modelCatalogRoute{}, errConfig
	}
	suffix, catalogPath := "", "models"
	local := kind == catalogOllama || kind == catalogLMStudio || kind == catalogMagpie
	switch kind {
	case catalogOpenAI:
		suffix = "/responses"
	case catalogAnthropic:
		suffix = "/messages"
	case catalogGemini:
		suffix = "/openai/chat/completions"
	case catalogDeepSeek, catalogOpenRouter:
		suffix = "/chat/completions"
		if kind == catalogOpenRouter {
			catalogPath = "models/user"
		}
	case catalogOllama:
		suffix, catalogPath = "/v1/chat/completions", "api/tags"
	case catalogLMStudio:
		suffix = "/chat/completions"
	case catalogMagpie:
		suffix, catalogPath = "/v1/chat/completions", "v1/models"
	default:
		return modelCatalogRoute{}, errConfig
	}
	if !strings.HasSuffix(u.Path, suffix) {
		return modelCatalogRoute{}, errConfig
	}
	basePath := strings.TrimSuffix(u.Path, suffix)
	if basePath == "" {
		basePath = "/"
	}
	if basePath != "/" {
		basePath = strings.TrimRight(basePath, "/")
	}
	if basePath == "/" {
		u.Path = "/" + catalogPath
	} else {
		u.Path = basePath + "/" + catalogPath
	}
	u.RawPath = ""
	u.RawQuery = ""
	u.Fragment = ""
	if path.Clean(u.Path) != u.Path {
		return modelCatalogRoute{}, errConfig
	}
	return modelCatalogRoute{kind: kind, endpoint: u, local: local}, nil
}

func validCatalogAPIKey(key string) bool {
	if key == "" || len(key) > 8192 {
		return false
	}
	return strings.IndexFunc(key, func(r rune) bool { return r < '!' || r > '~' }) == -1
}

func catalogBodyLimit(local bool) int64 {
	if local {
		return catalogLocalBodyLimit
	}
	return catalogCloudBodyLimit
}

func catalogRequest(ctx context.Context, endpoint string, kind modelCatalogKind, key string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, errConfig
	}
	req.GetBody = nil
	req.Header.Set("Accept", "application/json")
	switch kind {
	case catalogGemini:
		req.Header.Set("x-goog-api-key", key)
	case catalogAnthropic:
		req.Header.Set("x-api-key", key)
		req.Header.Set("anthropic-version", "2023-06-01")
	case catalogMagpie:
		req.Header.Set("Authorization", "Bearer "+magpieCatalogClient)
	default:
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
	}
	return req, nil
}

func catalogRoundTrip(req *http.Request, base http.RoundTripper, gate *privacy.GuardedTransport, maxBody int64) (int, []byte, error) {
	if req == nil || req.Context() == nil || base == nil {
		return 0, nil, errConfig
	}
	if err := req.Context().Err(); err != nil {
		return 0, nil, err
	}
	var response *http.Response
	var err error
	if gate != nil {
		response, err = gate.Send(req, false)
	} else {
		response, err = base.RoundTrip(req)
	}
	if err != nil {
		if ctxErr := req.Context().Err(); ctxErr != nil {
			return 0, nil, ctxErr
		}
		if denied := privacy.Denial(err); denied != nil {
			return 0, nil, denied
		}
		return 0, nil, errTransport
	}
	if response == nil {
		return 0, nil, ErrModelCatalogUnavailable
	}
	if response.Body != nil {
		defer response.Body.Close()
	}
	if response.StatusCode != http.StatusOK {
		return response.StatusCode, nil, nil
	}
	if response.Body == nil {
		return 0, nil, ErrModelCatalogUnavailable
	}
	media, params, err := parseCatalogMediaType(response.Header)
	if err != nil || media != "application/json" || response.Header.Get("Content-Encoding") != "" {
		return 0, nil, ErrInvalidModelCatalog
	}
	if params["charset"] != "" && !strings.EqualFold(params["charset"], "utf-8") {
		return 0, nil, ErrInvalidModelCatalog
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, maxBody+1))
	if err != nil {
		if ctxErr := req.Context().Err(); ctxErr != nil {
			return 0, nil, ctxErr
		}
		return 0, nil, ErrModelCatalogUnavailable
	}
	if int64(len(data)) > maxBody {
		return 0, nil, ErrInvalidModelCatalog
	}
	return response.StatusCode, data, nil
}

func parseCatalogMediaType(header http.Header) (string, map[string]string, error) {
	values := header.Values("Content-Type")
	if len(values) != 1 {
		return "", nil, ErrInvalidModelCatalog
	}
	media, params, err := mime.ParseMediaType(values[0])
	return media, params, err
}

func catalogStatusError(status int) error {
	switch status {
	case http.StatusOK:
		return nil
	case http.StatusUnauthorized, http.StatusForbidden:
		return ErrCredential
	case http.StatusPaymentRequired:
		return ErrBalance
	case http.StatusTooManyRequests:
		return ErrRateLimit
	default:
		return ErrModelCatalogUnavailable
	}
}

type catalogNextKind uint8

const (
	catalogDone catalogNextKind = iota
	catalogToken
	catalogOffset
)

type catalogNextPage struct {
	kind  catalogNextKind
	value int
	token string
}

func decodeModelCatalog(data []byte, kind modelCatalogKind, offset int) ([]ModelOption, catalogNextPage, error) {
	switch kind {
	case catalogGemini:
		var page geminiModelList
		if err := json.Unmarshal(data, &page); err != nil {
			return nil, catalogNextPage{}, ErrInvalidModelCatalog
		}
		models := make([]ModelOption, 0, len(page.Models))
		for _, entry := range page.Models {
			if !strings.HasPrefix(entry.Name, "models/") || !containsString(entry.SupportedGenerationMethods, "generateContent") {
				continue
			}
			if option, ok := makeModelOption(strings.TrimPrefix(entry.Name, "models/"), entry.DisplayName); ok {
				models = append(models, option)
			}
		}
		if page.NextPageToken == "" {
			return models, catalogNextPage{kind: catalogDone}, nil
		}
		return models, catalogNextPage{kind: catalogToken, token: page.NextPageToken}, nil
	case catalogOllama:
		var page ollamaModelList
		if err := json.Unmarshal(data, &page); err != nil || page.Models == nil {
			return nil, catalogNextPage{}, ErrInvalidModelCatalog
		}
		models := make([]ModelOption, 0, len(page.Models))
		for _, entry := range page.Models {
			id := entry.Name
			if isOllamaCloudModel(id) || entry.RemoteModel != "" || entry.RemoteHost != "" {
				continue
			}
			if option, ok := makeModelOption(id, ""); ok {
				models = append(models, option)
			}
		}
		return models, catalogNextPage{kind: catalogDone}, nil
	case catalogLMStudio:
		var page lmStudioModelList
		if err := json.Unmarshal(data, &page); err != nil || page.Data == nil {
			return nil, catalogNextPage{}, ErrInvalidModelCatalog
		}
		models := make([]ModelOption, 0, len(page.Data))
		for _, entry := range page.Data {
			if entry.Type == "embedding" || entry.Type == "decision" {
				continue
			}
			if option, ok := makeModelOption(entry.ID, ""); ok {
				models = append(models, option)
			}
		}
		return models, catalogNextPage{kind: catalogDone}, nil
	case catalogMagpie:
		var page magpieModelList
		if err := json.Unmarshal(data, &page); err != nil || page.Data == nil {
			return nil, catalogNextPage{}, ErrInvalidModelCatalog
		}
		models := make([]ModelOption, 0, len(page.Data))
		for _, entry := range page.Data {
			if entry.Kind != "" && entry.Kind != "chat" {
				continue
			}
			if option, ok := makeModelOption(entry.ID, entry.DisplayName); ok {
				models = append(models, option)
			}
		}
		return models, catalogNextPage{kind: catalogDone}, nil
	default:
		var page standardModelList
		if err := json.Unmarshal(data, &page); err != nil || page.Data == nil {
			return nil, catalogNextPage{}, ErrInvalidModelCatalog
		}
		models := make([]ModelOption, 0, len(page.Data))
		for _, entry := range page.Data {
			input := entry.InputModalities
			output := entry.OutputModalities
			if entry.Architecture != nil {
				if entry.Architecture.InputModalities != nil {
					input = entry.Architecture.InputModalities
				}
				if entry.Architecture.OutputModalities != nil {
					output = entry.Architecture.OutputModalities
				}
			}
			if hasTextModality(input) == false || hasTextModality(output) == false {
				continue
			}
			name := entry.DisplayName
			if name == "" {
				name = entry.Name
			}
			if option, ok := makeModelOption(entry.ID, name); ok {
				models = append(models, option)
			}
		}
		switch kind {
		case catalogAnthropic:
			if page.HasMore != nil && *page.HasMore {
				if page.LastID == "" {
					return nil, catalogNextPage{}, ErrInvalidModelCatalog
				}
				return models, catalogNextPage{kind: catalogToken, token: page.LastID}, nil
			}
		case catalogOpenRouter:
			if page.TotalCount != nil {
				if *page.TotalCount < 0 || len(page.Data) > int(^uint(0)>>1)-offset {
					return nil, catalogNextPage{}, ErrInvalidModelCatalog
				}
				next := offset + len(page.Data)
				if next < *page.TotalCount {
					return models, catalogNextPage{kind: catalogOffset, value: next}, nil
				}
			}
		}
		return models, catalogNextPage{kind: catalogDone}, nil
	}
}

func hasTextModality(modalities []string) bool {
	return modalities == nil || containsString(modalities, "text")
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func makeModelOption(id, name string) (ModelOption, bool) {
	if !ValidModelID(id) {
		return ModelOption{}, false
	}
	name = strings.TrimSpace(name)
	if !validCatalogName(name) {
		name = id
	}
	return ModelOption{ID: id, Name: name}, true
}

func validCatalogName(value string) bool {
	if value == "" || !utf8.ValidString(value) || utf8.RuneCountInString(value) > 200 || strings.TrimSpace(value) != value {
		return false
	}
	return strings.IndexFunc(value, unicode.IsControl) == -1
}

func isOllamaCloudModel(id string) bool {
	value := strings.ToLower(id)
	return strings.HasSuffix(value, ":cloud") || strings.HasSuffix(value, "-cloud")
}

type standardModelList struct {
	Data       []standardModelEntry `json:"data"`
	HasMore    *bool                `json:"has_more"`
	LastID     string               `json:"last_id"`
	TotalCount *int                 `json:"total_count"`
}

type standardModelEntry struct {
	ID               string                  `json:"id"`
	Name             string                  `json:"name"`
	DisplayName      string                  `json:"display_name"`
	InputModalities  []string                `json:"input_modalities"`
	OutputModalities []string                `json:"output_modalities"`
	Architecture     *modelArchitectureEntry `json:"architecture"`
}

type modelArchitectureEntry struct {
	InputModalities  []string `json:"input_modalities"`
	OutputModalities []string `json:"output_modalities"`
}

type geminiModelList struct {
	Models        []geminiModelEntry `json:"models"`
	NextPageToken string             `json:"nextPageToken"`
}

type geminiModelEntry struct {
	Name                       string   `json:"name"`
	DisplayName                string   `json:"displayName"`
	SupportedGenerationMethods []string `json:"supportedGenerationMethods"`
}

type ollamaModelList struct {
	Models []ollamaModelEntry `json:"models"`
}

type ollamaModelEntry struct {
	Name        string `json:"name"`
	RemoteModel string `json:"remote_model"`
	RemoteHost  string `json:"remote_host"`
}

type lmStudioModelList struct {
	Data []lmStudioModelEntry `json:"data"`
}

type lmStudioModelEntry struct {
	ID   string `json:"id"`
	Type string `json:"type"`
}

type magpieModelList struct {
	Data []magpieModelEntry `json:"data"`
}

type magpieModelEntry struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name"`
	Kind        string `json:"kind"`
}

type magpieIdentity struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// checkMagpie verifies that the selected loopback service is Magpie before
// either catalog access or inference. The probe is a small identity GET only.
func (c *Client) checkMagpie(ctx context.Context) error {
	if c == nil {
		return errConfig
	}
	return c.checkMagpieWithTransport(ctx, c.transport)
}

// checkMagpieWithTransport is the mockable boundary used by local tests and
// by other same-package request flows that already own a RoundTripper.
func (c *Client) checkMagpieWithTransport(ctx context.Context, transport http.RoundTripper) error {
	if ctx == nil {
		return errConfig
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if c == nil || !c.local || c.config.CustomProtocol != "magpie" || transport == nil {
		return errConfig
	}
	u, err := url.Parse(c.config.Endpoint)
	if err != nil || !strings.HasSuffix(u.Path, "/v1/chat/completions") {
		return errConfig
	}
	basePath := strings.TrimSuffix(u.Path, "/v1/chat/completions")
	if basePath == "" {
		basePath = "/"
	}
	if basePath == "/" {
		u.Path = "/api/hello"
	} else {
		u.Path = strings.TrimRight(basePath, "/") + "/api/hello"
	}
	u.RawPath, u.RawQuery, u.Fragment = "", "", ""
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return errConfig
	}
	request.Header.Set("Accept", "application/json")
	status, data, err := catalogRoundTrip(request, transport, nil, catalogHelloBodyLimit)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return ErrMagpieIdentity
	}
	var identity magpieIdentity
	if err := json.Unmarshal(data, &identity); err != nil || identity.Name != "magpie" || strings.TrimSpace(identity.Version) == "" {
		return ErrMagpieIdentity
	}
	return ctx.Err()
}

func itoa(value int) string {
	return strconv.Itoa(value)
}
