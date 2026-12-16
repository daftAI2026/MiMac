// [INPUT] Offline catalog snapshots, current device reservation and bundle resources.
// [OUTPUT] Existing ATVV route with one warmable offline runtime and pressure cleanup.
// [POS] Wires local ASR lifecycle and host activity to the existing audio route. Update CLAUDE.md when this changes.
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"

	"github.com/egoist/mygo"
	"mimac.local/mimac/internal/adapters/localasr"
	"mimac.local/mimac/internal/adapters/xiaomi/atvv"
	"mimac.local/mimac/internal/audiosession"
	"mimac.local/mimac/internal/voicetools"
)

const localASRToolID = "voice-local-asr"

func discoverLocalASR(ctx context.Context, _ voicetools.Locator) voicetools.Snapshot {
	root := os.Getenv("MIMAC_LOCAL_ASR_DIR")
	if root == "" {
		var err error
		root, err = hostDataPath("asr-plugins")
		if err != nil {
			return voicetools.Snapshot{State: voicetools.ReadError, Source: "无法定位模型目录"}
		}
	}
	catalog, err := localasr.Inspect(ctx, root)
	result := voicetools.Snapshot{State: voicetools.ReadError, SettingsPath: root, ModelID: catalog.SelectedID}
	selectedCatalog := false
	for _, model := range catalog.Models {
		result.Models = append(result.Models, voicetools.ModelChoice{
			ID: model.ID, Name: model.DisplayName, Imported: model.Imported,
			Installed: model.Installed, Ready: model.Ready, NeedsManifest: model.NeedsManifest,
		})
		if model.ID == catalog.SelectedID {
			selectedCatalog = !model.Imported
		}
	}
	// This slice belongs to the host snapshot. Sort once in discovery,
	// outside the UI loop, including partial inventories returned with errors.
	sortLocalASRModels(result.Models)
	switch {
	case errors.Is(err, localasr.ErrNoPlugin):
		result.State = voicetools.ConfigMissing
		if catalog.SelectedID == "" {
			result.Source = fmt.Sprintf("目录有 %d 个模型可选，尚未安装", localasr.CatalogModelCount())
		} else {
			result.Source = "所选模型未安装，导入后请重新读取"
		}
	case errors.Is(err, localasr.ErrSetup):
		result.State = voicetools.ConfigMissing
		result.Source = "模型文件已校验，请补齐模型清单"
	case errors.Is(err, localasr.ErrChoose):
		result.State = voicetools.ConfigMissing
		result.Source = "请选择识别模型"
	case errors.Is(err, localasr.ErrAssets):
		result.State = voicetools.ConfigMissing
		result.Source = "所选模型文件缺失或校验失败"
		if selectedCatalog {
			if errors.Is(err, localasr.ErrAssetMissing) {
				result.Source = "模型未安装，导入后请重新读取"
			} else {
				result.Source = "模型文件校验失败，请核对版本后重新读取"
			}
		}
	case errors.Is(err, localasr.ErrManifest):
		result.Source = "模型清单无效"
	case err != nil:
		result.Source = "无法读取模型目录"
	default:
		// A different manifest path retires the route and its loaded model.
		result.State, result.AppPath, result.Source = voicetools.Ready, catalog.Plugin.Path, catalog.Plugin.DisplayName
	}
	return result
}

func localASRAudioRouteFactory(ctx context.Context, config audioRouteConfig) (liveAudioRoute, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	owner, err := atvv.OpenDeviceOwner(config.Generation, filepath.Join(config.ResourcesPath, "libMiMacATVV.dylib"))
	if owner == nil {
		return nil, err
	}
	route, routeErr := newLocalASRRoute(ctx, config, func(ctx context.Context, key atvv.StreamKey) (audiosession.Source, error) {
		return owner.PrepareSource(ctx, key)
	}, owner.Close, beginDirectTranscript, mygo.Power.KeepRunning)
	if routeErr != nil {
		return nil, errors.Join(err, routeErr, owner.Close())
	}
	route.discardUnclaimed = owner.DiscardUnclaimedPress
	return route, err
}

func newLocalASRRoute(ctx context.Context, config audioRouteConfig, source xiaomiAudioSourceFactory, closeDevice func() error,
	capture func() (transcriptTarget, error), keepRunning func(string) func()) (*localASRDirectRoute, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if closeDevice == nil {
		return nil, errors.New("local ASR: missing device owner")
	}
	runtime := localasr.NewRuntime(config.ResourcesPath, keepRunning)
	warmContext, cancelWarmup := context.WithCancel(ctx)
	if !hostOffline.attach(runtime) {
		cancelWarmup()
		_ = runtime.Close()
		return nil, errOfflineBusy
	}
	closeRoute := func() error {
		cancelWarmup()
		hostOffline.retire(runtime)
		return closeDevice()
	}
	route, err := newDirectRecognitionRoute(localASRToolID, config.Generation, source, closeRoute,
		func(ctx context.Context) (localRecognizer, error) {
			cancelWarmup()
			lease, err := hostOffline.acquire(ctx, offlineLive)
			if err != nil {
				return nil, err
			}
			if lease.runtime != runtime {
				lease.release()
				return nil, context.Canceled
			}
			sink, err := runtime.Open(lease.ctx, config.AppPath)
			if err != nil {
				lease.release()
				return nil, err
			}
			return &leasedRecognizer{sink, lease}, nil
		}, capture)
	if err != nil {
		cancelWarmup()
		hostOffline.retire(runtime)
		return nil, err
	}
	route.drainTimeout = localasr.DrainTimeout
	return &localASRDirectRoute{
		directRecognitionRoute: route, runtime: runtime,
		warmContext: warmContext, cancelWarmup: cancelWarmup, manifestPath: config.AppPath,
	}, nil
}

// localASRDirectRoute starts its background warmup only after the existing
// connection has created this route with device ownership. It never opens a
// second device route or owns a second worker.
type localASRDirectRoute struct {
	*directRecognitionRoute
	runtime      *localasr.Runtime
	warmContext  context.Context
	cancelWarmup context.CancelFunc
	manifestPath string
}

func (r *localASRDirectRoute) Start() error {
	if err := r.directRecognitionRoute.Start(); err != nil {
		return err
	}
	go func() {
		lease, err := hostOffline.acquire(r.warmContext, offlineWarm)
		if err != nil {
			return
		}
		defer lease.release()
		if lease.runtime != r.runtime {
			return
		}
		if err := r.runtime.Warm(lease.ctx, r.manifestPath); err != nil && !errors.Is(err, context.Canceled) {
			log.Printf("local ASR: background warmup: %v", err)
		}
	}()
	return nil
}

func (r *localASRDirectRoute) ReclaimIdle() {
	if r != nil {
		// An activity acquisition may still be queued on MyGo's main thread.
		// Fence that warmup before deciding whether its worker is idle.
		r.cancelWarmup()
		hostOffline.cancelBackground()
		go r.runtime.ReclaimIdle()
	}
}

func localASRToolStatus(tool *voiceTool) string {
	switch {
	case !tool.active:
		return "未启用"
	case tool.busy:
		return "正在检查离线模型"
	case tool.snapshot.State == voicetools.Ready:
		return "已配置：" + tool.snapshot.Source
	default:
		return tool.snapshot.Source
	}
}
