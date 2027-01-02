// [INPUT] Offline catalog, verified manifest and configuration-owned runtime.
// [OUTPUT] Exclusively leased local recognition with admission failure attribution.
// [POS] Offline model selection and recognition.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"context"
	"errors"
	"fmt"
	"os"

	"mimac.local/mimac/internal/adapters/localasr"
	"mimac.local/mimac/internal/voicetools"
)

const localASRToolID = "voice-local-asr"

func discoverLocalASR(ctx context.Context, _ voicetools.Locator) voicetools.Snapshot {
	return discoverLocalSelection(ctx, &recognitionConfig{})
}

func discoverLocalSelection(ctx context.Context, selected *recognitionConfig) voicetools.Snapshot {
	return discoverOfflineCatalog(ctx, "", selected, nil)
}

func discoverOfflineCatalog(ctx context.Context, resources string, selected *recognitionConfig, variants offlineVariants) voicetools.Snapshot {
	root := os.Getenv("MIMAC_LOCAL_ASR_DIR")
	if root == "" {
		var err error
		root, err = hostDataPath("asr-plugins")
		if err != nil {
			return voicetools.Snapshot{State: voicetools.ReadError, Source: "无法定位模型目录"}
		}
	}
	catalog, err := localasr.InspectWithResources(ctx, root, resources)
	result := voicetools.Snapshot{State: voicetools.ReadError, SettingsPath: root, ModelID: catalog.SelectedID}
	selectedCatalog := false
	for _, model := range catalog.Models {
		if variants != nil && !model.Imported && model.MLX.Supported {
			choice := offlineVariant{model: model, draft: draftPreference(ctx, root, model.ID)}
			variants[model.ID] = choice
			if model.ID == catalog.SelectedID {
				selected.dflash = choice.useDraft()
			}
		}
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
		selected.local = catalog.Plugin
		result.State, result.AppPath, result.Source = voicetools.Ready, catalog.Plugin.Path, catalog.Plugin.DisplayName
	}
	return result
}

func localRecognition(config audioRouteConfig, capture func() (transcriptTarget, error), keepRunning func(string) func(), cancelWarmup func()) (*directRecognitionRoute, *localasr.Runtime, error) {
	runtime, err := hostOffline.configured(config, keepRunning)
	if err != nil {
		return nil, nil, err
	}
	open := func(ctx context.Context, v *compiledVocabulary) (localRecognizer, error) {
		if cancelWarmup != nil {
			cancelWarmup()
		}
		lease, err := hostOffline.acquire(ctx, offlineLive)
		if err != nil {
			return nil, err
		}
		if lease.runtime != runtime {
			lease.release()
			return nil, errOfflineRetire
		}
		var sink *localasr.Recognizer
		if config.local != nil {
			opts := localasr.RequestOptions{DFlashEnabled: config.dflash}
			if v != nil && managedQwen(config.local) {
				opts.Prompt, opts.LocalContext = v.prompt, v.localContext
			}
			sink, err = runtime.OpenVerifiedWithOptions(lease.ctx, config.local, opts)
		} else {
			sink, err = runtime.Open(lease.ctx, config.AppPath)
		}
		if err != nil {
			err = lease.failure(err)
			lease.release()
			return nil, err
		}
		return &leasedRecognizer{sink, lease}, nil
	}
	route, err := newDirectRecognitionRoute(localASRToolID, func(ctx context.Context) (localRecognizer, error) { return open(ctx, nil) }, capture)
	if err != nil {
		return nil, nil, err
	}
	route.openWithVocabulary = open
	route.earlyPieces = managedQwen(config.local)
	if config.local != nil && config.local.IsManaged() {
		route.batchPieces = !route.earlyPieces
		route.onPartial = config.OnPartial
		route.partialsEnabled = config.PartialsEnabled
	}
	route.readyOnPCM = true
	route.drainTimeout = localasr.DrainTimeout
	return route, runtime, nil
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

func managedQwen(plugin *localasr.Plugin) bool {
	if plugin == nil || !plugin.IsManaged() {
		return false
	}
	model, ok := localasr.RecommendedModel(plugin.ID)
	return ok && model.Family == localasr.FamilyQwen
}
