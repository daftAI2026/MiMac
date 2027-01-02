// [INPUT]: 依赖 internal/adapters/localasr 的安全下载/移入废纸篓能力、internal/voicetools 模型状态与 mygo 主线程派发。
// [OUTPUT]: 对外提供 shell 的模型下载、取消、移入废纸篓、进度渲染与按任务身份回读已校验组件的方法。
// [POS]: cmd/mimac 的离线模型传输状态协调器，供插件卡片、离线详情与首次设置共享任务，按任务身份回读并在退出时统一取消。
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package main

import (
	"context"
	"errors"
	"path/filepath"
	"strconv"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/localasr"
	"mimac.local/mimac/internal/voicetools"
)

// Transfer ownership outlives the card and its modal. Only the UI thread
// updates the map. Identity checks reject late progress after a retry.
type modelTransfer struct {
	asset           localasr.MLXAssetKind
	cancel          context.CancelFunc
	percent         int
	downloadedBytes int64
	totalBytes      int64
	cancelling      bool
	removing        bool
	failed          bool
}

func (job *modelTransfer) status() string {
	switch {
	case job.removing:
		return "正在移到废纸篓"
	case job.failed:
		return "下载或校验失败"
	case job.cancelling:
		return "正在取消"
	case job.percent >= 100:
		return "正在完成安装"
	case job.percent < 0:
		return "正在连接"
	default:
		return "正在下载 · " + strconv.Itoa(job.percent) + "%"
	}
}

// A successful manual installation supersedes any previous download error.
func (s *shell) transferForModel(model voicetools.ModelChoice) *modelTransfer {
	job := s.modelTransfers[model.ID]
	if job != nil && job.failed {
		v := s.voiceToolByID(localASRToolID).variant(model.ID)
		ready := model.Ready
		if job.asset != "" {
			ready = v.asset(job.asset).Verified
		} else if v.available() {
			ready = v.model.GGUFReady
		}
		if !ready && !model.Imported {
			return job
		}
		delete(s.modelTransfers, model.ID)
		return nil
	}
	return job
}

func (s *shell) modelTransferControl(c *ui.Context, a appearance, model voicetools.ModelChoice) {
	job := s.transferForModel(model)
	if job != nil && job.removing {
		return
	}
	if job != nil && !job.failed {
		catalogAction(c, a, "取消", "取消下载"+model.Name, job.cancelling, func() { job.cancelling = true; job.cancel() })
		return
	}
	if job != nil && job.asset != "" {
		catalogAction(c, a, "重试", "重试"+model.Name, s.toolLoadFailed || s.closing, func() { s.installMLX(s.voiceToolByID(localASRToolID), model.ID, job.asset) })
		return
	}
	if model.Ready || model.Imported || !localasr.DownloadSupported(model.ID) {
		return
	}
	title := "下载"
	if model.NeedsManifest {
		title = "校验文件"
	} else if job != nil {
		title = "重试"
	}
	tool := s.voiceToolByID(localASRToolID)
	catalogAction(c, a, title, title+model.Name, s.toolLoadFailed || s.closing || tool != nil && tool.busy, func() {
		s.installOfflineModel(tool, model)
	})
}

func (s *shell) beginModelTransfer(id string, removing bool) (context.Context, *modelTransfer, string) {
	if job := s.modelTransfers[id]; s.closing || s.toolLoadFailed || job != nil && !job.failed || !localasr.DownloadSupported(id) {
		return nil, nil, ""
	}
	tool := s.voiceToolByID(localASRToolID)
	root, err := localASRSettingsRoot(tool)
	if err != nil || !filepath.IsAbs(root) || tool == nil {
		s.toolError = "模型目录暂不可用"
		return nil, nil, ""
	}
	if s.modelTransfers == nil {
		s.modelTransfers = make(map[string]*modelTransfer)
	}
	ctx, cancel := context.WithCancel(context.Background())
	job := &modelTransfer{cancel: cancel, percent: -1, removing: removing}
	s.modelTransfers[id] = job
	s.toolError = ""
	return ctx, job, root
}

// Verifying a large model re-reads every file. Keep that work off the UI thread.
func (s *shell) startModelRemoval(id string) {
	ctx, job, root := s.beginModelTransfer(id, true)
	if job == nil {
		return
	}
	go func() {
		defer job.cancel()
		err := localasr.Remove(ctx, root, id, mygo.Shell.TrashItem)
		mygo.RunOnMain(func() { s.finishModelTransfer(id, job, err) })
	}()
}

func (s *shell) startModelTransfer(id string, download func(context.Context, string, string, func(localasr.DownloadProgress)) error, dispatch func(func())) *modelTransfer {
	ctx, job, root := s.beginModelTransfer(id, false)
	if job == nil {
		return nil
	}
	s.runModelTransfer(ctx, root, id, job, download, dispatch)
	return job
}

func (s *shell) runModelTransfer(ctx context.Context, root, id string, job *modelTransfer, download func(context.Context, string, string, func(localasr.DownloadProgress)) error, dispatch func(func())) {
	go func() {
		defer job.cancel()
		err := download(ctx, root, id, func(progress localasr.DownloadProgress) {
			dispatch(func() {
				if s.closing || s.modelTransfers[id] != job || job.cancelling || job.failed {
					return
				}
				job.percent = progress.Percent
				job.downloadedBytes = progress.DownloadedBytes
				job.totalBytes = progress.TotalBytes
				s.invalidateModelTransfer()
			})
		})
		dispatch(func() { s.finishModelTransfer(id, job, err) })
	}()
}

func (s *shell) invalidateModelTransfer() {
	if s.onboarding.step == onboardingStepVoice {
		s.invalidateOnboardingWindow()
	}
	s.invalidateSettingsModal()
}

func (s *shell) finishModelTransfer(id string, job *modelTransfer, err error) {
	if s.closing || s.modelTransfers[id] != job {
		return
	}
	if job.removing {
		delete(s.modelTransfers, id)
		if err != nil {
			s.toolError = "无法移到废纸篓，请打开模型目录检查自定义文件或权限"
		} else {
			if s.settingsModalID == "offline/"+id {
				s.closeSettingsModal()
			}
			s.inspectOfflineModels()
		}
	} else if err != nil && !errors.Is(err, context.Canceled) {
		job.failed = true
	} else {
		delete(s.modelTransfers, id)
		if err == nil {
			s.inspectOfflineModels()
		}
	}
	s.onboardingVoiceModelTransferFinished(id, job, err)
	s.invalidateModelTransfer()
}

func (s *shell) cancelModelTransfers() {
	// Active tools are stopped by the plugin runtime. A catalog-only
	// inspection of an inactive tool has no such owner.
	if tool := s.voiceToolByID(localASRToolID); tool != nil && !tool.active && tool.busy {
		tool.stop()
	}
	for _, job := range s.modelTransfers {
		job.cancel()
	}
	s.modelTransfers = nil
}

// General and Plugins can be the first page to need the local inventory.
// Reuse the existing asynchronous inspection without activating a model.
func (s *shell) ensureOfflineCatalog(tool *voiceTool) {
	if tool != nil && !tool.active && !tool.busy && tool.sequence == 0 && s.window != nil && !s.window.IsDestroyed() {
		s.inspectOfflineModels()
	}
}

// An explicit inspection may read the user's model folder without changing
// Enabled or Current. Keep the existing catalog visible during a refresh.
func (s *shell) inspectOfflineModels() {
	tool := s.voiceToolByID(localASRToolID)
	if tool == nil || s.closing {
		return
	}
	if tool.active {
		s.refreshVoiceTool(tool)
		return
	}
	if tool.cancel != nil {
		tool.cancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	tool.sequence++
	seq := tool.sequence
	tool.cancel, tool.busy = cancel, true
	resources := s.offlineResources
	go func() {
		defer cancel()
		variants := offlineVariants{}
		snapshot := discoverOfflineCatalog(ctx, resources, &recognitionConfig{}, variants)
		mygo.RunOnMain(func() {
			if s.closing || tool.active || tool.sequence != seq {
				return
			}
			if tool.completeAttempt(seq, snapshot, nil) {
				s.publishOfflineVariants(tool, variants)
				s.onboardingVoiceDiscoveryFinished(tool, seq)
			}
			s.invalidateModelTransfer()
		})
	}()
}
