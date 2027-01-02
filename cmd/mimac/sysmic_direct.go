// [INPUT] Confirmed device, microphone selection policy and selected tool revision.
// [OUTPUT] Frozen destination and coarse capture transport for the shared audio host.
// [POS] No listener, permission prompt or automatic provider fallback.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/egoist/mygo"
	"mimac.local/mimac/internal/adapters/localasr"
	"mimac.local/mimac/internal/adapters/sysmic"
	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/bridge"
)

// Catalog callers supply ready models and configured providers only.
func supportsSystemMic(tool string, provider speechProvider) bool {
	return tool == "voice-doubao" || tool == wetypeVoiceToolID || tool == appleSpeechToolID || tool == hexStreamToolID || tool == localASRToolID || tool == openAISpeechToolID && slices.Contains(speechProviders[:], provider)
}

func (s *shell) systemMicReady() bool {
	t := s.selectedVoiceTool()
	if voiceToolUsesNativeMarkedText(t) {
		_, err := s.keyboardIMEAction()
		return err == nil
	}
	return !s.toolLoadFailed && s.directTextVoiceSelected() && supportsSystemMic(t.id, t.cloud.provider)
}

type recognitionConfig struct {
	dflash bool
	local  *localasr.Plugin
	cloud  cloudSpeechSelection
}

type recognitionIdentity struct {
	tool                 string
	revision, routeEpoch uint64
	model, manifest      string
	recognitionConfig
}

func recognitionFor(t *voiceTool, epoch uint64) recognitionIdentity {
	return recognitionIdentity{tool: t.id, revision: t.sequence, routeEpoch: epoch, model: t.snapshot.ModelID, manifest: t.snapshot.AppPath, recognitionConfig: t.recognitionConfig}
}

func (id recognitionIdentity) changed(t *voiceTool) bool {
	return id.tool != "" && (t == nil || id != recognitionFor(t, id.routeEpoch))
}

func microphoneUID(source string) string {
	if source == "auto" {
		return ""
	}
	return source
}

// Use the claimed capture, never the settings inventory or its estimated UID.
func (p sessionPlan) micTraceFields() string {
	policy, transport := "auto", "unknown"
	if microphoneUID(p.micSource) != "" {
		policy = "fixed"
	}
	if p.micDevice != nil {
		if device := p.micDevice.Load(); device != nil {
			switch device.Transport {
			case "built-in":
				transport = "builtin"
			case "usb", "wired", "bluetooth":
				transport = device.Transport
			}
		}
	}
	return " input_device=keyboard mic_policy=" + policy + " mic_transport=" + transport
}

// Destinations own transcript leases and protocol-specific sink lifetimes.
// Runtime takes the returned sink even if source preparation fails.
type systemMicDestination interface {
	handoff() *transcriptTargetHandoff
	prepareSink(bridge.SessionToken) (audiosession.Resources, error)
}

func (r *directRecognitionRoute) handoff() *transcriptTargetHandoff { return r.targets }

func (r *directRecognitionRoute) prepareSink(token bridge.SessionToken) (audiosession.Resources, error) {
	sink := r.newSink()
	return r.attach(audiosession.Resources{Sink: sink}, sink, token)
}

type systemMicRoute struct {
	compat      *liveAudioConnection
	action      bridge.ActionPlan
	device      bridge.Device
	source      string
	identity    recognitionIdentity
	destination systemMicDestination
	prepare     func(context.Context, string, *sysmic.Fence) (*sysmic.Capture, error)
	deliver     func(bridge.SessionToken, string) (bool, error)
}

// Configure only after input activation and policy validation. Preparing the
// destination does not open the microphone, credentials or network.
func (s *shell) configureSystemMic(device bridge.Device, source, resources string) error {
	tool := s.selectedVoiceTool()
	if s.closing || s.liveAudio.retiring || s.report.AudioCleanupFailed || device.Generation() == 0 || !validMappingID(source) || strings.TrimSpace(source) != source || !s.systemMicReady() || device == s.liveAudio.owner {
		return errAudioSessionResourcesNotReady
	}
	cfg := audioRouteConfig{
		Locator: s.toolLocator, recognitionConfig: tool.recognitionConfig,
		AppPath: tool.snapshot.AppPath, ResourcesPath: resources,
		OnPartial: s.voiceOverlay.interim.publishProvider, PartialsEnabled: s.voiceOverlay.interim.PartialsEnabled,
	}
	var dest systemMicDestination
	var err error
	switch tool.id {
	case hexStreamToolID:
		dest, err = newHexRecognition(discoveryForHex(cfg), cfg.OnPartial, beginDirectTranscript)
	case appleSpeechToolID:
		dest, err = appleRecognition(cfg, beginDirectTranscript)
	case localASRToolID:
		dest, _, err = localRecognition(cfg, beginDirectTranscript, mygo.Power.KeepRunning, nil)
	case openAISpeechToolID:
		dest, err = cloudRecognition(cfg, beginDirectTranscript)
	default:
		return errAudioSessionResourcesNotReady
	}
	if err != nil {
		return err
	}
	s.liveAudio.epoch++
	return s.installSystemMic(&systemMicRoute{
		device: device, source: source, identity: recognitionFor(tool, s.liveAudio.epoch),
		destination: dest, prepare: sysmic.Prepare, deliver: s.finalTranscriptDelivery(dest.handoff().deliverFinal),
	})
}

func (s *shell) installSystemMic(m *systemMicRoute) error {
	if s.audioSession != nil && (s.audioSession.connection != nil && s.audioSession.toolID != m.identity.tool || s.audioSession.core.Snapshot().HasSession) {
		return errAudioSessionResourcesNotReady
	}
	s.liveAudio.system = m
	if s.audioSession == nil {
		s.liveAudio.toolID = m.identity.tool
		if err := s.plugins.Enable(audioSessionPlugin); err != nil {
			s.liveAudio.system = nil
			return err
		}
	}
	s.audioSession.toolID, s.liveAudio.toolID = m.identity.tool, m.identity.tool
	s.audioSession.system = m
	return nil
}

func (m *systemMicRoute) bind(plan *sessionPlan) {
	plan.system, plan.owner = m, m.device
	f := &sysmic.Fence{}
	plan.identity, plan.toolID, plan.micSource, plan.releaseSource = m.identity, m.identity.tool, m.source, f.Release
	plan.connection, plan.deliver, plan.action = m.compat, m.deliver, m.action
	frozen := *m
	actual := &atomic.Pointer[sysmic.Device]{}
	plan.micDevice = actual
	plan.prepare = func(ctx context.Context, t bridge.SessionToken) (audiosession.Resources, error) {
		return frozen.resources(ctx, t, f, actual)
	}
}

func (m systemMicRoute) resources(ctx context.Context, t bridge.SessionToken, f *sysmic.Fence, actual *atomic.Pointer[sysmic.Device]) (audiosession.Resources, error) {
	var res audiosession.Resources
	var err error
	if m.compat != nil {
		res, err = m.compat.Prepare(ctx, t)
		if err == nil && (res.SampleRate != sysmic.Rate || res.WaitReceiver == nil || res.WatchReceiver == nil || res.RecoverableReceiverStop == nil || res.ReadyOnPCM) {
			return res, errAudioSessionResourcesNotReady
		}
	} else {
		res, err = m.destination.prepareSink(t)
		res.SampleRate, res.ReadyOnPCM = sysmic.Rate, true
	}
	if err != nil {
		return res, err
	}
	capture, err := m.prepare(ctx, microphoneUID(m.source), f)
	if capture == nil {
		return res, errors.Join(err, errAudioSessionResourcesNotReady)
	}
	source, claimErr := capture.Claim()
	if claimErr != nil {
		return res, errors.Join(err, claimErr)
	}
	res.Source = source
	res.SourceFault = source.Faults()
	if err != nil {
		return res, err
	}
	device := capture.Device()
	actual.Store(&device)
	return res, source.Start(ctx)
}
