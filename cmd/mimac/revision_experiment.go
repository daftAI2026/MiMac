// [INPUT] Explicit one-run flags and the host's exact application identity.
// [OUTPUT] Process-scoped local revision and a separately confirmed history action.
// [POS] Development experiment entry point. See CLAUDE.md.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md

package main

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"mimac.local/mimac/internal/textpolish"
)

const (
	localRevisionExperimentBundleID         = "dev.mimac.app.dev"
	localRevisionExperimentPortHelp         = "one-run only: TCP port of the trusted local service (1-65535); no setting is saved"
	localRevisionExperimentModelHelp        = "one-run only: exact model ID exposed by the trusted local service"
	localRevisionExperimentDuringSpeechHelp = "explicit consent: sends dictation text to the specified trusted local service, possibly before key release; applies to this process only"
)

var (
	errLocalRevisionExperimentIdentity = errors.New("local revision experiment requires the exact MiMac Dev bundle and --device-access")
	errLocalRevisionExperimentFlags    = errors.New("local revision experiment requires all three explicit valid flags")
)

type localRevisionExperimentArgs struct {
	Port                 string
	Model                string
	DuringSpeech         string
	PortProvided         bool
	ModelProvided        bool
	DuringSpeechProvided bool
}

func (a localRevisionExperimentArgs) provided() bool {
	return a.PortProvided || a.ModelProvided || a.DuringSpeechProvided
}

// buildLocalRevisionExperiment turns a complete, explicit CLI authorization
// into one process-scoped local revision configuration. It never loads or
// persists credentials, endpoint preferences, or model settings.
func buildLocalRevisionExperiment(args localRevisionExperimentArgs, appName, bundleID string, deviceAccess bool, parent context.Context) (*localRevisionConfig, context.CancelFunc, error) {
	if !args.provided() {
		return nil, nil, nil
	}

	development, identityErr := developmentIdentity(appName, bundleID, deviceAccess)
	if identityErr != nil || !development || appName != developmentAppName || bundleID != localRevisionExperimentBundleID || !deviceAccess {
		return nil, nil, errLocalRevisionExperimentIdentity
	}
	if !args.PortProvided || !args.ModelProvided || !args.DuringSpeechProvided || args.DuringSpeech != "true" || parent == nil {
		return nil, nil, errLocalRevisionExperimentFlags
	}

	port, ok := parseLocalRevisionPort(args.Port)
	if !ok || !validLocalRevisionModel(args.Model) {
		return nil, nil, errLocalRevisionExperimentFlags
	}
	endpoint := textpolish.Config{
		Endpoint:           "http://127.0.0.1:" + strconv.Itoa(port) + "/v1/chat/completions",
		Model:              args.Model,
		AllowLoopbackHTTP:  true,
		CompactLocalPrompt: true,
	}
	client, err := textpolish.NewClient(endpoint)
	if err != nil {
		return nil, nil, errLocalRevisionExperimentFlags
	}
	grant, revoke := context.WithCancel(parent)
	return &localRevisionConfig{
		PausePreview: true,
		manual:       &endpoint,
		grant:        grant,
		options: textpolish.LiveOptions{
			Client: client, Authorized: true, HoldForLong: true, CarrySentence: true,
		},
		tailBudget: 1500 * time.Millisecond,
	}, revoke, nil
}

func parseLocalRevisionPort(raw string) (int, bool) {
	if len(raw) == 0 || len(raw) > 5 {
		return 0, false
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < '0' || raw[i] > '9' {
			return 0, false
		}
	}
	port, err := strconv.Atoi(raw)
	return port, err == nil && port >= 1 && port <= 65535
}

func validLocalRevisionModel(model string) bool {
	if len(model) == 0 || len(model) > 128 || strings.ContainsAny(model, "\r\n") {
		return false
	}
	if !localRevisionModelAlphaNumeric(model[0]) || !localRevisionModelAlphaNumeric(model[len(model)-1]) {
		return false
	}
	for i := 0; i < len(model); i++ {
		c := model[i]
		if !localRevisionModelAlphaNumeric(c) && c != '.' && c != '_' && c != ':' && c != '/' && c != '-' {
			return false
		}
	}
	if strings.Contains(model, "..") || strings.Contains(model, "//") || strings.Contains(model, "/./") || strings.Contains(model, "/../") {
		return false
	}
	return true
}

func localRevisionModelAlphaNumeric(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}
