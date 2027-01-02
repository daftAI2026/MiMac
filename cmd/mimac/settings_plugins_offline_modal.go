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
	if recommended && recommendation.Family == localasr.FamilyQwen && s.vocabularyEditor.open && s.vocabularyEditor.modelID == model.ID {
		s.vocabularySettings(c, a, tool, model.ID)
		return
	}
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
	rows := []func(){
		func() { settingsValueRow(c, &a.theme, a.fonts.body, "模型", model.Name) },
		func() { settingsValueRow(c, &a.theme, a.fonts.body, "来源", localASRModelSource(model, recommended)) },
	}
	if recommended {
		variant := tool.variant(model.ID)
		if variant.available() {
			rows = append(rows, func() {
				settingsValueRow(c, &a.theme, a.fonts.body, "本机识别", variant.summary(model, localASRModelStatus(model)))
			})
			rows = append(rows, s.mlxRows(c, a, tool, model, variant)...)
		}
		sizeLabel := "体积"
		if recommendation.Family == localasr.FamilyQwen && !model.Imported {
			sizeLabel = "GGUF 主模型"
		}
		rows = append(rows,
			func() { settingsValueRow(c, &a.theme, a.fonts.body, "语种", recommendation.Languages) },
			func() { settingsValueRow(c, &a.theme, a.fonts.body, sizeLabel, recommendation.Size) },
		)
		if hint := catalogMemoryHint(model, s.modelMemoryBytes); hint != "" {
			rows = append(rows, func() { settingsValueRow(c, &a.theme, a.fonts.body, "内存建议", hint) })
		}
		if !model.Imported && variant.available() {
			rows = append(rows, func() { s.ggufRow(c, a, tool, model, variant) })
		} else if !model.Imported {
			job := s.transferForModel(model)
			canTransfer := (job != nil && !job.removing) || (!model.Ready && !model.Imported && !model.NeedsManifest && localasr.DownloadSupported(model.ID))
			canRemove := model.Ready && localasr.DownloadSupported(model.ID) && job == nil && s.modalVoiceTool("offline/"+model.ID) == nil
			if job != nil || canTransfer || canRemove {
				rows = append(rows, func() {
					ui.Column(c).FillWidth().MinWidth(0).Padding(settingsRowPadding, 0).Gap(spaceSM).Children(func() {
						if job != nil {
							ui.Text(c, job.status()).FontSize(a.fonts.caption).Role(ui.RoleStatus)
							if !job.failed && !job.removing {
								ui.Progress(c, float64(job.percent)/100).FillWidth().TextColor(a.theme.Text).Label("下载" + model.Name)
							}
						}
						s.modelTransferControl(c, a, model)
						if canRemove {
							catalogAction(c, a, "移到废纸篓", "将"+model.Name+"移到废纸篓", tool == nil || tool.busy || s.speechConfigurationBusy(), func() {
								s.startModelRemoval(model.ID)
							})
						}
					})
				})
			}
		}
	}
	if recommended && recommendation.SourceURL != "" {
		rows = append(rows, func() {
			ui.Column(c).FillWidth().MinWidth(0).Padding(settingsRowPadding, 0).Children(func() {
				sourceLabel := "打开模型来源"
				if variant := tool.variant(id); variant.available() {
					sourceLabel = "打开 GGUF 来源"
				}
				if appButton(c, a, sourceLabel, false).Clicked() {
					if err := mygo.Shell.OpenExternal(recommendation.SourceURL); err != nil {
						s.toolError = "无法打开模型来源"
					}
				}
			})
		})
	}
	if recommended && recommendation.Family == localasr.FamilyQwen {
		rows = append(rows, func() { s.vocabularySettingsEntry(c, a, tool, model.ID) })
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
			ui.Text(c, "模型文件").FontSize(a.fonts.caption).TextColor(a.theme.TextMuted)
			for _, file := range files {
				ui.Text(c, file.Path).FillWidth().MinWidth(0).FontSize(a.fonts.caption).TextColor(a.theme.TextMuted)
			}
		}
		if manifestPath != "" {
			settingsValueRow(c, &a.theme, a.fonts.body, "模型目录", modelDir)
			sectionLine(c, a)
			settingsValueRow(c, &a.theme, a.fonts.body, "plugin.json", manifestPath)
		}
		if model.Imported && !manifestValid {
			s.settingsModalError(c, a, "plugin.json 无法读取或内容与此模型不匹配")
		}
		if modelDir != "" {
			if appButton(c, a, "打开模型目录", false).Clicked() {
				if err := os.MkdirAll(modelDir, 0700); err != nil || mygo.Shell.OpenPath(modelDir) != nil {
					s.toolError = "无法打开模型目录"
				}
			}
		}
		if recommended || model.Imported {
			if appButton(c, a, "复制 plugin.json 清单", false).Clicked() {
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
			}
		}
		if tool != nil && !tool.busy && appButton(c, a, "重新检查", s.speechConfigurationBusy()).Clicked() && !s.speechConfigurationBusy() {
			s.inspectOfflineModels()
		}
	}
	rows = append(rows, func() {
		ui.Column(c).FillWidth().MinWidth(0).Padding(settingsRowPadding, 0).Gap(spaceSM).Children(func() {
			if !model.Imported && !model.NeedsManifest && localasr.DownloadSupported(model.ID) {
				title := "手动安装与文件"
				if tool.variant(id).available() {
					title = "GGUF 手动安装与文件"
				}
				ui.Collapsible(c, title, &s.offlineFilesExpanded, func() {
					ui.Column(c).FillWidth().MinWidth(0).Gap(spaceSM).Children(manual)
				}).FillWidth()
			} else {
				manual()
			}
		})
	})
	settingsListGroup(c, a, rows...).Role(ui.RoleGroup).Label("离线模型详情")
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
