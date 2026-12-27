package main

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestBuildLocalRevisionExperimentRequiresExplicitExactDevDeviceAdmission(t *testing.T) {
	parent, stopParent := context.WithCancel(context.Background())
	defer stopParent()

	args := localRevisionExperimentArgs{
		Port: "43127", Model: "local-fixture:v2", DuringSpeech: "true",
		PortProvided: true, ModelProvided: true, DuringSpeechProvided: true,
	}
	cfg, revoke, err := buildLocalRevisionExperiment(args, developmentAppName, localRevisionExperimentBundleID, true, parent)
	if err != nil {
		t.Fatal(err)
	}
	if cfg == nil || revoke == nil {
		t.Fatal("complete explicit Dev authorization did not enable the process experiment")
	}
	if !cfg.PausePreview || cfg.grant == nil || cfg.grant.Err() != nil || cfg.options.Client == nil || !cfg.options.Authorized || !cfg.options.HoldForLong || !cfg.options.CarrySentence || cfg.tailBudget != 1500*time.Millisecond {
		t.Fatalf("unexpected local revision configuration: %+v", cfg)
	}
	revoke()
	if cfg.grant.Err() == nil {
		t.Fatal("revoking the local authorization did not cancel its context")
	}

	cfg, revoke, err = buildLocalRevisionExperiment(localRevisionExperimentArgs{}, "MiMac", "dev.mimac.app", false, parent)
	if err != nil || cfg != nil || revoke != nil {
		t.Fatalf("no experiment flags should stay disabled: config=%v revoke=%v err=%v", cfg, revoke != nil, err)
	}
}

func TestBuildLocalRevisionExperimentRejectsIdentityAndOptionNegativeControls(t *testing.T) {
	parent := context.Background()
	valid := localRevisionExperimentArgs{
		Port: "43127", Model: "secret-model-sentinel", DuringSpeech: "true",
		PortProvided: true, ModelProvided: true, DuringSpeechProvided: true,
	}
	for _, tc := range []struct {
		name       string
		args       localRevisionExperimentArgs
		appName    string
		bundleID   string
		device     bool
		wantErr    bool
		wantNoLeak string
	}{
		{name: "wrong bundle under Dev display name", args: valid, appName: developmentAppName, bundleID: "dev.mimac.app", device: true, wantErr: true, wantNoLeak: valid.Model},
		{name: "wrong display name under Dev bundle", args: valid, appName: "MiMac", bundleID: localRevisionExperimentBundleID, device: true, wantErr: true, wantNoLeak: valid.Model},
		{name: "isolated Dev mode", args: valid, appName: developmentAppName, bundleID: localRevisionExperimentBundleID, wantErr: true, wantNoLeak: valid.Model},
		{name: "device access required", args: valid, appName: developmentAppName, bundleID: localRevisionExperimentBundleID, wantErr: true, wantNoLeak: valid.Model},
		{name: "port too low", args: withExperimentPort(valid, "0"), appName: developmentAppName, bundleID: localRevisionExperimentBundleID, wantErr: true},
		{name: "port too high", args: withExperimentPort(valid, "65536"), appName: developmentAppName, bundleID: localRevisionExperimentBundleID, wantErr: true},
		{name: "non numeric port", args: withExperimentPort(valid, "secret-port-sentinel"), appName: developmentAppName, bundleID: localRevisionExperimentBundleID, wantErr: true, wantNoLeak: "secret-port-sentinel"},
		{name: "model newline", args: withExperimentModel(valid, "model\nsecret-model-sentinel"), appName: developmentAppName, bundleID: localRevisionExperimentBundleID, wantErr: true, wantNoLeak: "secret-model-sentinel"},
		{name: "model path traversal", args: withExperimentModel(valid, "model/../secret-model-sentinel"), appName: developmentAppName, bundleID: localRevisionExperimentBundleID, wantErr: true, wantNoLeak: "secret-model-sentinel"},
		{name: "model shell punctuation", args: withExperimentModel(valid, "model$(secret-model-sentinel)"), appName: developmentAppName, bundleID: localRevisionExperimentBundleID, wantErr: true, wantNoLeak: "secret-model-sentinel"},
		{name: "partial flags", args: localRevisionExperimentArgs{Port: "43127", PortProvided: true}, appName: developmentAppName, bundleID: localRevisionExperimentBundleID, wantErr: true},
		{name: "explicit false", args: localRevisionExperimentArgs{Port: "43127", Model: "local-fixture", DuringSpeech: "false", PortProvided: true, ModelProvided: true, DuringSpeechProvided: true}, appName: developmentAppName, bundleID: localRevisionExperimentBundleID, wantErr: true},
		{name: "missing explicit during speech", args: localRevisionExperimentArgs{Port: "43127", Model: "local-fixture", PortProvided: true, ModelProvided: true}, appName: developmentAppName, bundleID: localRevisionExperimentBundleID, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, revoke, err := buildLocalRevisionExperiment(tc.args, tc.appName, tc.bundleID, tc.device, parent)
			if tc.wantErr != (err != nil) {
				t.Fatalf("configuration=%v revoke=%v err=%v; want error=%t", cfg, revoke != nil, err, tc.wantErr)
			}
			if cfg != nil || revoke != nil {
				t.Fatal("negative control created an authorization")
			}
			if tc.wantNoLeak != "" && strings.Contains(err.Error(), tc.wantNoLeak) {
				t.Fatalf("error leaked a supplied value: %v", err)
			}
		})
	}
}

func withExperimentPort(args localRevisionExperimentArgs, port string) localRevisionExperimentArgs {
	args.Port = port
	return args
}

func withExperimentModel(args localRevisionExperimentArgs, model string) localRevisionExperimentArgs {
	args.Model = model
	return args
}
