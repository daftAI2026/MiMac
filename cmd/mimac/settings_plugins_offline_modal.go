// [INPUT] Verified local model files, import manifests, memory hints and catalog metadata.
// [OUTPUT] Model details and custom import instructions without runtime startup prompts.
// [POS] Offline model detail modal. Update CLAUDE.md with this contract.
package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/localasr"
	"mimac.local/mimac/internal/voicetools"
)

func (s *shell) localASRModelSettings(c *ui.Context, a appearance, tool *voiceTool, id string) {
	var model voicetools.ModelChoice
	if tool != nil {
		modelIndex := slices.IndexFunc(tool.snapshot.Models, func(model voicetools.ModelChoice) bool { return model.ID == id })
		if modelIndex >= 0 {
			model = tool.snapshot.Models[modelIndex]
		}
	}
	if model.ID == "" {
		recommendation, ok := localasr.RecommendedModel(id)
		if !ok {
			s.settingsModalError(c, a, "没有找到此离线模型，请重新读取模型目录")
			return
		}
		model = voicetools.ModelChoice{ID: recommendation.ID, Name: recommendation.Name}
	}
	recommendation, recommended := localasr.RecommendedModel(model.ID)
	modelDir, manifestPath := "", ""
	if root, err := localASRSettingsRoot(tool); err == nil && filepath.IsAbs(root) {
		modelDir = filepath.Join(root, model.ID)
		manifestPath = filepath.Join(modelDir, "plugin.json")
	}
	var manifest localasr.Manifest
	var manifestJSON []byte
	manifestValid := false
	if model.Imported && manifestPath != "" {
		manifest, manifestJSON, manifestValid = readImportedLocalASRManifest(manifestPath, model.ID)
	}
	variant := tool.variant(model.ID)
	dual := recommended && !model.Imported && variant.available()
	rows := []func(){
		func() { settingsValueRow(c, &a.theme, a.fonts.body, "来源", localASRModelSource(model, recommended)) },
	}
	if recommended {
		rows = append(rows, func() { settingsValueRow(c, &a.theme, a.fonts.body, "语种", recommendation.Languages) })
		if hint := catalogMemoryHint(model, s.modelMemoryBytes); hint != "" {
			rows = append(rows, func() { settingsValueRow(c, &a.theme, a.fonts.body, "内存建议", hint) })
		}
	}
	settingsListGroup(c, a, rows...).Role(ui.RoleGroup).Label("离线模型详情")
	if recommended && !model.Imported {
		var source func()
		if recommendation.SourceURL != "" {
			source = func() {
				label := "模型来源"
				if dual {
					label = "GGUF 来源"
				}
				s.settingsExternalLinkButton(c, a, "offline-source/"+model.ID, label, recommendation.SourceURL)
			}
		}
		settingsModalSection(c, a, "识别引擎", source, func() {
			if dual {
				settingsListGroup(c, a, func() {
					s.mlxAssetRow(c, a, tool, model, localasr.MLXAssetMain, "MLX 主模型")
				}, func() { s.ggufRow(c, a, tool, model, variant) })
				hint := "优先使用 MLX。不可用时，使用已安装的 GGUF。"
				if !variant.model.MLX.BackendReady && variant.model.GGUFReady {
					hint = "GGUF 已就绪。安装 MLX 后优先使用 MLX。"
				}
				settingsSheetNote(c, a, hint)
				return
			}
			job := s.transferForModel(model)
			settingsGroup(c, a, func() {
				localASRSettingsRow(c).Children(func() {
					title := "主模型"
					if recommendation.Family == localasr.FamilyQwen {
						title = "GGUF 主模型"
					}
					ui.Text(c, title).Grow(1).MinWidth(0).FontSize(a.fonts.body)
					status := recommendation.Size
					if model.Ready {
						status = "已就绪，" + status
					}
					if job != nil {
						status = job.status()
					}
					ui.Text(c, status).FontSize(a.fonts.caption).TextColor(a.theme.TextMuted).Role(ui.RoleStatus)
					s.modelTransferControl(c, a, model)
					if model.Ready && localasr.DownloadSupported(model.ID) && job == nil && s.modalVoiceTool("offline/"+model.ID) == nil {
						catalogAction(c, a, "移到废纸篓", "将"+model.Name+"移到废纸篓", tool == nil || tool.busy || s.speechConfigurationBusy(), func() { s.startModelRemoval(model.ID) })
					}
				})
				if job != nil && !job.failed && !job.removing {
					ui.Progress(c, float64(job.percent)/100).FillWidth().TextColor(a.theme.Text).Label("下载" + model.Name)
				}
			})
		})
	}
	manual := func() {
		files := recommendation.Files
		if model.Imported {
			files = nil
			if manifestValid {
				files = manifest.ModelFiles
			}
		}
		if len(files) > 0 {
			localASRSettingsRow(c).Children(func() {
				ui.Text(c, "模型文件").FontSize(a.fonts.body).Shrink(0)
				ui.Column(c).Grow(1).MinWidth(0).Gap(spaceXS).Children(func() {
					for _, file := range files {
						ui.Text(c, file.Path).FillWidth().MinWidth(0).FontSize(a.fonts.caption).TextColor(a.theme.TextMuted).TextAlign(ui.End)
					}
				})
			})
		}
		pathAction := func(label, path, action string, fn func()) {
			sectionLine(c, a)
			localASRSettingsRow(c).Children(func() {
				ui.Column(c).Grow(1).MinWidth(0).Gap(spaceXS).Children(func() {
					ui.Text(c, label).FontSize(a.fonts.body)
					if path != "" {
						ui.Text(c, path).FillWidth().MinWidth(0).FontSize(a.fonts.caption).SingleLine().TruncateStart().TextColor(a.theme.TextMuted).Tooltip(path)
					}
				})
				catalogAction(c, a, action, action, false, fn)
			})
		}
		if modelDir != "" {
			pathAction("模型目录", modelDir, "打开模型目录", func() {
				if err := os.MkdirAll(modelDir, 0700); err != nil || mygo.Shell.OpenPath(modelDir) != nil {
					s.toolError = "无法打开模型目录"
				}
			})
		}
		if recommended || model.Imported {
			pathAction("plugin.json", manifestPath, "复制 plugin.json 清单", func() {
				raw := manifestJSON
				var err error
				if !model.Imported {
					raw, err = json.MarshalIndent(recommendation.ManagedManifest(), "", "  ")
				} else if !manifestValid {
					err = os.ErrInvalid
				}
				if err != nil || s.writeDictationClipboard(string(raw)+"\n") != nil {
					s.toolError = "无法复制模型清单"
				}
			})
		} else if manifestPath != "" {
			settingsValueRow(c, &a.theme, a.fonts.body, "plugin.json", manifestPath)
		}
		if model.Imported && !manifestValid {
			s.settingsModalError(c, a, "plugin.json 无法读取或内容与此模型不匹配")
		}
	}
	revealFiles := false
	filesGroup := settingsGroup(c, a, func() {
		localASRSettingsRow(c).Children(func() {
			title := "手动安装与文件"
			if dual {
				title = "GGUF 手动安装与文件"
			}
			if !model.Imported && !model.NeedsManifest && localasr.DownloadSupported(model.ID) {
				disclosure := ui.Collapsible(c, title, &s.offlineFilesExpanded, func() {}).Grow(1).MinWidth(0)
				revealFiles = disclosure.Changed() && s.offlineFilesExpanded
			} else {
				ui.Text(c, title).FontSize(a.fonts.body).Grow(1).MinWidth(0)
			}
			if tool != nil {
				catalogAction(c, a, "重新检查", "重新检查", tool.busy || s.speechConfigurationBusy(), func() { s.inspectOfflineModels() })
			}
		})
		if s.offlineFilesExpanded || model.Imported || model.NeedsManifest || !localasr.DownloadSupported(model.ID) {
			manual()
		}
	})
	if revealFiles {
		filesGroup.ScrollIntoView(ui.ScrollIntoViewOptions{Block: ui.ScrollCenter})
	}
}

func readImportedLocalASRManifest(path, modelID string) (localasr.Manifest, []byte, bool) {
	file, err := os.Open(path)
	if err != nil {
		return localasr.Manifest{}, nil, false
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > 64*1024 {
		return localasr.Manifest{}, nil, false
	}
	raw, err := io.ReadAll(io.LimitReader(file, 64*1024+1))
	if err != nil || len(raw) > 64*1024 {
		return localasr.Manifest{}, nil, false
	}
	var manifest localasr.Manifest
	if json.Unmarshal(raw, &manifest) != nil || manifest.ID != modelID {
		return localasr.Manifest{}, nil, false
	}
	return manifest, raw, true
}

func localASRModelSource(model voicetools.ModelChoice, recommended bool) string {
	if model.Imported {
		return localASRImportedGroup
	}
	if recommended {
		return "MiMac 推荐"
	}
	return "本机目录"
}

func (s *shell) localASRSettingsPathAvailable() bool {
	tool := s.voiceToolByID(localASRToolID)
	root, err := localASRSettingsRoot(tool)
	return tool != nil && err == nil && filepath.IsAbs(root)
}

func (s *shell) openLocalASRModelDirectory(c *ui.Context) {
	tool := s.voiceToolByID(localASRToolID)
	root, err := localASRSettingsRoot(tool)
	if err != nil || tool == nil || !filepath.IsAbs(root) {
		s.toolError = "模型目录暂不可用"
		return
	}
	if err := os.MkdirAll(root, 0700); err != nil || mygo.Shell.OpenPath(root) != nil {
		s.toolError = "无法打开模型目录"
	}
	c.Invalidate()
}
