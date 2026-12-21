// [INPUT] Confirmed device, resolved microphone UID and selected tool revision.
// [OUTPUT] Frozen direct route for the shared audio host.
// [POS] No listener, permission prompt or automatic provider fallback.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"context"
	"errors"

	"github.com/egoist/mygo"
	"mimac.local/mimac/internal/adapters/localasr"
	"mimac.local/mimac/internal/adapters/sysmic"
	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/bridge"
)

type recognitionConfig struct {
	local *localasr.Plugin
	cloud cloudSpeechSelection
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

type systemMicRoute struct {
	device      bridge.Device
	uid         string
	identity    recognitionIdentity
	destination *directRecognitionRoute
	prepare     func(context.Context, string, *sysmic.Fence) (*sysmic.Capture, error)
	deliver     func(bridge.SessionToken, string) (bool, error)
}

// Configure only after input activation and UID resolution. Preparing the
// destination does not open the microphone, credentials or network.
func (s *shell) configureSystemMic(device bridge.Device, uid, resources string) error {
	tool := s.selectedVoiceTool()
	if s.closing || s.liveAudio.retiring || s.report.AudioCleanupFailed || device.Generation() == 0 || uid == "" || !s.directTextVoiceSelected() || device == s.liveAudio.owner {
		return errAudioSessionResourcesNotReady
	}
	cfg := audioRouteConfig{recognitionConfig: tool.recognitionConfig, AppPath: tool.snapshot.AppPath, ResourcesPath: resources, OnPartial: s.voiceOverlay.interim.publishProvider, PartialsEnabled: s.voiceOverlay.interim.PartialsEnabled}
	var dest *directRecognitionRoute
	var err error
	switch tool.id {
	case localASRToolID:
		dest, _, err = localRecognition(cfg, beginDirectTranscript, mygo.Power.KeepRunning, nil)
	case openAISpeechToolID:
		if tool.cloud.provider != seedProvider {
			return errAudioSessionResourcesNotReady
		}
		dest, err = cloudRecognition(cfg, tool.cloud, beginDirectTranscript)
	default:
		return errAudioSessionResourcesNotReady
	}
	if err != nil {
		return err
	}
	s.liveAudio.epoch++
	return s.installSystemMic(&systemMicRoute{device: device, uid: uid, identity: recognitionFor(tool, s.liveAudio.epoch), destination: dest, prepare: sysmic.Prepare, deliver: s.finalTranscriptDelivery(dest.deliverFinalTranscript)})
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

func (m systemMicRoute) bind(plan *sessionPlan) {
	f := &sysmic.Fence{}
	plan.identity, plan.toolID, plan.micUID, plan.releaseSource = m.identity, m.identity.tool, m.uid, f.Release
	plan.connection, plan.deliver = nil, m.deliver
	plan.prepare = func(ctx context.Context, t bridge.SessionToken) (audiosession.Resources, error) {
		return m.resources(ctx, t, f)
	}
}

func (m systemMicRoute) resources(ctx context.Context, t bridge.SessionToken, f *sysmic.Fence) (audiosession.Resources, error) {
	sink := m.destination.newSink()
	res, err := m.destination.attach(audiosession.Resources{Sink: sink, SampleRate: sysmic.Rate, ReadyOnPCM: true}, sink, t)
	if err != nil {
		return res, err
	}
	capture, err := m.prepare(ctx, m.uid, f)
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
	return res, source.Start(ctx)
}
