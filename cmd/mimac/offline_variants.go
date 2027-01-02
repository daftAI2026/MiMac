// [INPUT] Adapter-owned asset inventory, signed runtime availability and one explicit model choice.
// [OUTPUT] Per-model downloads, shared VAD readiness and optional draft decisions.
// [POS] Host settings. The adapter alone locates, validates and opens executables and weights.
package main

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/localasr"
	"mimac.local/mimac/internal/voicetools"
)

type offlineVariants map[string]offlineVariant
type offlineVariant struct {
	model localasr.ModelChoice
	draft bool
}

func (t *voiceTool) variant(id string) offlineVariant {
	if t != nil && t.id == localASRToolID {
		return t.offline[id]
	}
	return offlineVariant{}
}

func (v offlineVariant) available() bool {
	m := v.model
	return !m.Imported && m.MLX.Supported && m.MLX.RuntimeReady
}

func (v offlineVariant) useDraft() bool {
	return v.draft && v.available() && v.model.MLX.BackendReady && v.model.MLX.Draft.Verified
}

func (v offlineVariant) asset(k localasr.MLXAssetKind) localasr.MLXAssetStatus {
	switch k {
	case localasr.MLXAssetMain:
		return v.model.MLX.Main
	case localasr.MLXAssetVAD:
		return v.model.MLX.VAD
	case localasr.MLXAssetDraft:
		return v.model.MLX.Draft
	}
	return localasr.MLXAssetStatus{}
}

func draftPreferencePath(root, id string) string { return filepath.Join(root, ".dflash-"+id) }
func draftPreference(ctx context.Context, root, id string) bool {
	if _, ok := localasr.RecommendedModel(id); !ok || !filepath.IsAbs(root) {
		return false
	}
	b, err := voicetools.ReadRegularFile(ctx, draftPreferencePath(root, id), 8)
	return err == nil && string(b) == "on\n"
}

func (s *shell) setOfflineDraft(t *voiceTool, id string, enabled bool) {
	v := t.variant(id)
	if t == nil || t.busy || s.speechConfigurationBusy() || !v.available() || !v.model.MLX.BackendReady || !v.model.MLX.Draft.Verified || v.model.ID != id {
		return
	}
	if _, ok := localasr.RecommendedModel(id); !ok {
		return
	}
	root, err := localASRSettingsRoot(t)
	value := "off"
	if enabled {
		value = "on"
	}
	if err != nil || !filepath.IsAbs(root) || saveSpeechSettingsFile(draftPreferencePath(root, id), []byte(value)) != nil {
		s.toolError = "无法保存本机模型设置"
		return
	}
	s.toolError = ""
	if t.snapshot.ModelID == id && s.liveAudio.connection != nil && s.liveAudio.toolID == t.id {
		s.retireLiveAudio()
	}
	s.inspectOfflineModels()
}

// Keep working models (including an existing GGUF installation) in place.
// The first explicitly confirmed MLX download includes missing VAD data only.
// Draft weights always require their own action.
func (v offlineVariant) firstInstall(m voicetools.ModelChoice) bool {
	return v.available() && v.model.ID == m.ID && !m.Ready && !m.Imported && !m.NeedsManifest && !v.model.GGUFInstalled && !v.model.MLX.Main.Verified
}

func assetSize(n int64) string {
	if n < 10_000_000 {
		return fmt.Sprintf("%.2f MB", float64(n)/1e6)
	}
	return fmt.Sprintf("%.1f MB", float64(n)/1e6)
}

func (t *voiceTool) offlineSummary(m voicetools.ModelChoice, fallback string) string {
	if t != nil && t.busy && len(t.snapshot.Models) == 0 {
		return "正在检查本机模型"
	}
	return t.variant(m.ID).summary(m, fallback)
}

func (v offlineVariant) summary(m voicetools.ModelChoice, fallback string) string {
	if !v.available() || m.Imported || m.ID != v.model.ID {
		return fallback
	}
	if v.model.MLX.BackendReady {
		if v.useDraft() {
			return "已就绪 · MLX · DFlash 已开启"
		}
		return "已就绪 · MLX"
	}
	if v.firstInstall(m) {
		size := v.model.MLX.Main.Bytes
		label := "MLX"
		if !v.model.MLX.VAD.Verified {
			size += v.model.MLX.VAD.Bytes
			label += " + VAD"
		}
		return label + " · " + assetSize(size)
	}
	return fallback
}

type mlxDownload func(context.Context, string, string, localasr.MLXAssetKind, func(localasr.DownloadProgress)) error

type mlxTransferIO struct {
	fetch    mlxDownload
	dispatch func(func())
}

func (v offlineVariant) download(ctx context.Context, root, id string, k localasr.MLXAssetKind, report func(localasr.DownloadProgress), fetch mlxDownload) error {
	if !v.available() || id != v.model.ID || v.asset(k).Bytes <= 0 {
		return localasr.ErrAssets
	}
	steps := []localasr.MLXAssetKind{k}
	if k == localasr.MLXAssetMain && !v.model.MLX.VAD.Verified {
		steps = []localasr.MLXAssetKind{localasr.MLXAssetVAD, k}
	}
	var total, done int64
	for _, step := range steps {
		if a := v.asset(step); !a.Verified {
			total += a.Bytes
		}
	}
	for _, step := range steps {
		if err := ctx.Err(); err != nil {
			return err
		}
		a := v.asset(step)
		if a.Verified {
			continue
		}
		if err := fetch(ctx, root, id, step, func(p localasr.DownloadProgress) {
			p.DownloadedBytes = done + min(a.Bytes, p.DownloadedBytes)
			p.TotalBytes = total
			p.Percent = int(100 * p.DownloadedBytes / total)
			if report != nil {
				report(p)
			}
		}); err != nil {
			return err
		}
		done += a.Bytes
	}
	return nil
}

// One VAD directory is shared by compatible models. Do not race a second
// writer against installation or unlink data still used by another model.
func (s *shell) sharedVADBusy(t *voiceTool, id string, removing bool) bool {
	for other, job := range s.modelTransfers {
		if other != id && !job.failed && (job.asset == localasr.MLXAssetMain || job.asset == localasr.MLXAssetVAD) {
			return true
		}
	}
	if removing && t != nil {
		for other, v := range t.offline {
			if other != id && v.model.MLX.Main.Verified {
				return true
			}
		}
	}
	return false
}

func (s *shell) installOfflineModel(t *voiceTool, m voicetools.ModelChoice) *modelTransfer {
	if m.Ready || m.Imported || t == nil || t.busy {
		return nil
	}
	if t.variant(m.ID).firstInstall(m) {
		return s.installMLX(t, m.ID, localasr.MLXAssetMain)
	}
	return s.startModelTransfer(m.ID, localasr.Download, mygo.RunOnMain)
}

func (s *shell) installMLX(t *voiceTool, id string, k localasr.MLXAssetKind) *modelTransfer {
	v := t.variant(id)
	if t == nil || t.busy || !v.available() || v.asset(k).Verified || v.asset(k).Bytes <= 0 {
		return nil
	}
	if (k == localasr.MLXAssetVAD || k == localasr.MLXAssetMain && !v.model.MLX.VAD.Verified) && s.sharedVADBusy(t, id, false) {
		s.toolError = "语音检测模型正在更新，请稍后重试"
		return nil
	}
	io := s.offlineTransfers
	if io.fetch == nil {
		io.fetch = localasr.DownloadMLX
	}
	if io.dispatch == nil {
		io.dispatch = mygo.RunOnMain
	}
	ctx, job, root := s.beginModelTransfer(id, false)
	if job == nil {
		return nil
	}
	job.asset = k
	fetch := func(ctx context.Context, root, id string, part localasr.MLXAssetKind, report func(localasr.DownloadProgress)) error {
		if err := io.fetch(ctx, root, id, part, report); err != nil {
			return err
		}
		// VAD is committed independently. An interrupted main model download
		// must not roll back the status of an already verified component.
		if k == localasr.MLXAssetMain && part == localasr.MLXAssetVAD {
			io.dispatch(func() { s.acceptSharedVAD(t, id, job) })
		}
		return nil
	}
	s.runModelTransfer(ctx, root, id, job, func(ctx context.Context, root, id string, report func(localasr.DownloadProgress)) error {
		return v.download(ctx, root, id, k, report, fetch)
	}, io.dispatch)
	return job
}

func (s *shell) acceptSharedVAD(t *voiceTool, id string, job *modelTransfer) {
	if s.closing || s.modelTransfers[id] != job || t != s.voiceToolByID(localASRToolID) {
		return
	}
	for key, v := range t.offline {
		a := &v.model.MLX.VAD
		if a.Bytes <= 0 || a.Verified {
			continue
		}
		a.Source = localasr.MLXAssetSourceExternal
		a.Present, a.Verified, a.Corrupt = true, true, false
		t.offline[key] = v
	}
	s.invalidateModelTransfer()
}

func (s *shell) removeMLX(t *voiceTool, id string, k localasr.MLXAssetKind) {
	a := t.variant(id).asset(k)
	if t == nil || t.busy || s.speechConfigurationBusy() || !a.Verified || a.Source != localasr.MLXAssetSourceExternal || s.modalVoiceTool("offline/"+id) != nil {
		return
	}
	if k == localasr.MLXAssetVAD && s.sharedVADBusy(t, id, true) {
		return
	}
	ctx, job, root := s.beginModelTransfer(id, true)
	if job == nil {
		return
	}
	job.asset = k
	go func() {
		defer job.cancel()
		err := localasr.RemoveMLXAsset(ctx, root, id, k, mygo.Shell.TrashItem)
		mygo.RunOnMain(func() { s.finishModelTransfer(id, job, err) })
	}()
}

func (s *shell) mlxAssetRow(c *ui.Context, a appearance, t *voiceTool, model voicetools.ModelChoice, k localasr.MLXAssetKind, name string) {
	id := model.ID
	v := t.variant(id)
	suffix := ""
	if k == localasr.MLXAssetDraft {
		suffix = "（" + model.Name + "）"
	}
	asset := v.asset(k)

	job := s.transferForModel(model)
	busy := t.busy || s.speechConfigurationBusy() || s.toolLoadFailed || job != nil && !job.failed
	if k == localasr.MLXAssetVAD && s.sharedVADBusy(t, id, false) {
		busy = true
	}
	label := assetSize(asset.Bytes)
	if k == localasr.MLXAssetMain && !asset.Verified && !v.model.MLX.VAD.Verified {
		label = "含 VAD · " + assetSize(asset.Bytes+v.model.MLX.VAD.Bytes)
	}
	switch {
	case job != nil && job.asset == k:
		label = job.status()
	case asset.Verified && asset.Source == localasr.MLXAssetSourceBundle:
		label = "应用内置"
	case asset.Verified:
		label = "已安装 · " + label
	case asset.Corrupt:
		label = "校验失败 · " + label
	}
	localASRSettingsRow(c).Key(id + "/" + string(k)).Children(func() {
		ui.Text(c, name).FontSize(a.fonts.body).Grow(1).MinWidth(0)
		ui.Text(c, label).FontSize(a.fonts.caption).TextColor(a.theme.TextMuted).Role(ui.RoleStatus)
		switch {
		case job != nil && job.asset == k && !job.failed:
			if !job.removing {
				catalogAction(c, a, "取消", "取消下载"+name+suffix, job.cancelling, func() { job.cancelling = true; job.cancel() })
			}
		case !asset.Verified:
			action := "下载"
			if job != nil && job.failed && job.asset == k {
				action = "重试"
			}
			catalogAction(c, a, action, action+name+suffix, busy, func() { s.installMLX(t, id, k) })
		case asset.Source == localasr.MLXAssetSourceExternal && (k != localasr.MLXAssetVAD || !s.sharedVADBusy(t, id, true)) && s.modalVoiceTool("offline/"+id) == nil:
			catalogAction(c, a, "移到废纸篓", "将"+name+suffix+"移到废纸篓", busy, func() { s.removeMLX(t, id, k) })
		}
	})
}

func (s *shell) publishOfflineVariants(tool *voiceTool, variants offlineVariants) {
	tool.offline = variants
	// The native form only receives state changes, not MyGo invalidations.
	if s.preferencesForm != nil && s.page == pageGeneral {
		s.syncPreferencesForm()
	}
}

func (s *shell) hasOfflineComponents() bool {
	t := s.voiceToolByID(localASRToolID)
	if t == nil {
		return false
	}
	for _, v := range t.offline {
		if v.available() && (v.model.MLX.VAD.Bytes > 0 || v.model.MLX.Draft.Bytes > 0) {
			return true
		}
	}
	return false
}

// Keep retry and cancellation on the original owner of the shared VAD transfer.
func (s *shell) sharedVADModel(t *voiceTool) (voicetools.ModelChoice, bool) {
	var choice voicetools.ModelChoice
	if t == nil {
		return choice, false
	}
	for _, m := range t.snapshot.Models {
		v := t.variant(m.ID)
		if !v.available() || v.model.MLX.VAD.Bytes == 0 {
			continue
		}
		if job := s.transferForModel(m); job != nil && job.asset == localasr.MLXAssetVAD {
			return m, true
		}
		if choice.ID == "" || m.ID == t.snapshot.ModelID {
			choice = m
		}
	}
	return choice, choice.ID != ""
}

func (s *shell) offlineComponents(c *ui.Context, a appearance) {
	t := s.voiceToolByID(localASRToolID)
	if !s.hasOfflineComponents() || len(t.snapshot.Models) == 0 {
		localASRCaption(c, a, "当前没有可管理的本机识别组件。")
		return
	}
	if m, ok := s.sharedVADModel(t); ok {
		settingsModalSection(c, a, "共享组件", nil, func() {
			settingsListGroup(c, a, func() { s.mlxAssetRow(c, a, t, m, localasr.MLXAssetVAD, "语音检测 VAD") })
			settingsSheetNote(c, a, "检测到语音后才使用本机热词。安装兼容的 MLX 主模型时自动下载一次。")
		})
	}
	for _, m := range t.snapshot.Models {
		id := m.ID
		v := t.variant(id)
		if !v.available() || v.model.MLX.Draft.Bytes == 0 {
			continue
		}
		settingsModalSection(c, a, m.Name, nil, func() {
			settingsListGroup(c, a, func() {
				s.mlxAssetRow(c, a, t, m, localasr.MLXAssetDraft, "DFlash 草稿")
			}, func() {
				on := v.useDraft()
				disabled := !v.model.MLX.BackendReady || !v.model.MLX.Draft.Verified || t.busy || s.toolLoadFailed || s.speechConfigurationBusy()
				if job := s.modelTransfers[id]; job != nil && !job.failed {
					disabled = true
				}
				localASRSettingsRow(c).Children(func() {
					ui.Column(c).Grow(1).MinWidth(0).Gap(spaceXS).Children(func() {
						ui.Text(c, "本机识别加速（实验）").FontSize(a.fonts.body)
						hint := "主模型校验 DFlash 草稿。加速不可用时，继续用主模型。"
						if !v.model.MLX.BackendReady {
							hint = "请先在插件中安装此型号的 MLX 主模型。"
						} else if !v.model.MLX.Draft.Verified {
							hint = "下载匹配的草稿后可以启用。"
						}
						localASRCaption(c, a, hint)
					})
					catalogSwitch(c, id+"/draft", "启用 DFlash（"+m.Name+"）", &on, disabled, func(val bool) { s.setOfflineDraft(t, id, val) })
				})
			})
		})
	}
}

// GGUF is always a separate, explicit action when a compatible MLX runtime exists.
func (s *shell) ggufRow(c *ui.Context, a appearance, t *voiceTool, m voicetools.ModelChoice, v offlineVariant) {
	job := s.transferForModel(m)
	busy := s.speechConfigurationBusy() || s.toolLoadFailed || t.busy || job != nil && !job.failed
	localASRSettingsRow(c).Children(func() {
		label := "未安装"
		if v.model.GGUFReady {
			label = "已就绪"
		} else if v.model.GGUFInstalled {
			label = "需校验"
		}
		if job != nil && job.asset == "" {
			label = job.status()
		}
		ui.Text(c, "GGUF 主模型").FontSize(a.fonts.body).Grow(1).MinWidth(0)
		if rec, ok := localasr.RecommendedModel(m.ID); ok && (job == nil || job.asset != "") {
			label += "，" + rec.Size
		}
		ui.Text(c, label).FontSize(a.fonts.caption).TextColor(a.theme.TextMuted).Role(ui.RoleStatus)
		switch {
		case job != nil && job.asset == "" && !job.failed:
			if !job.removing {
				catalogAction(c, a, "取消", "取消下载 GGUF", job.cancelling, func() { job.cancelling = true; job.cancel() })
			}
		case !v.model.GGUFReady && localasr.DownloadSupported(m.ID):
			title := "下载"
			if v.model.GGUFInstalled {
				title = "校验文件"
			}
			catalogAction(c, a, title, title+" GGUF", busy, func() { s.startModelTransfer(m.ID, localasr.Download, mygo.RunOnMain) })
		case v.model.GGUFReady && s.modalVoiceTool("offline/"+m.ID) == nil:
			catalogAction(c, a, "移到废纸篓", "将 GGUF 移到废纸篓", busy, func() { s.startModelRemoval(m.ID) })
		}
	})
}
