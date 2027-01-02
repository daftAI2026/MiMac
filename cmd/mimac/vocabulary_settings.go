// [INPUT] A vocabulary snapshot and explicit edits from the Qwen settings view.
// [OUTPUT] Personal hotwords and explicit preset-specific grants that saves through vocabularyHost.
// [POS] Qwen offline model settings. Update CLAUDE.md with this contract.
package main

import (
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/vocabulary"
)

const newPersonalHotwordPriority = 9

type vocabularyEditorState struct {
	open      bool
	loading   bool
	saving    bool
	modelID   string
	sequence  uint64
	original  *vocabulary.Document
	draft     *vocabulary.Document
	newTerm   string
	errorText string
	postMain  func(func()) // Test seam; the app always uses MyGo's main-thread dispatcher.
}

func cloneVocabularyDocument(document vocabulary.Document) vocabulary.Document {
	clone := document
	if document.ActiveProject != nil {
		active := *document.ActiveProject
		clone.ActiveProject = &active
	}
	clone.Projects = slices.Clone(document.Projects)
	clone.Entries = slices.Clone(document.Entries)
	for i := range clone.Entries {
		clone.Entries[i].Aliases = slices.Clone(document.Entries[i].Aliases)
		clone.Entries[i].Cloud = slices.Clone(document.Entries[i].Cloud)
	}
	return clone
}

func vocabularyEditorEntryEditable(entry vocabulary.Entry) bool {
	return entry.Scope == vocabulary.Global && entry.Hint && entry.Replace == vocabulary.None &&
		len(entry.Aliases) == 0 && !entry.Protect &&
		(len(entry.Cloud) == 0 || len(entry.Cloud) == 1 && entry.Cloud[0] == qwenLiveProvider.key)
}

func vocabularyEditorDirty(editor *vocabularyEditorState) bool {
	return editor != nil && editor.original != nil && editor.draft != nil && !reflect.DeepEqual(*editor.original, *editor.draft)
}

func vocabularyEditorHasPendingTerm(editor *vocabularyEditorState) bool {
	return editor != nil && strings.TrimSpace(editor.newTerm) != ""
}

func nextPersonalHotwordID(document vocabulary.Document) string {
	// PressView already orders ties by ID. Allocate a descending, fixed-width
	// sequence for new local words without renumbering existing grants or aliases.
	const prefix = "personal-hotword-"
	last := uint64(vocabulary.MaxRevision)
	for _, e := range document.Entries {
		raw, ok := strings.CutPrefix(e.ID, prefix)
		if !ok || len(raw) != 16 {
			continue
		}
		if n, err := strconv.ParseUint(raw, 10, 64); err == nil && n < last {
			last = n
		}
	}
	if last == 0 {
		return ""
	}
	return fmt.Sprintf("%s%016d", prefix, last-1)
}

func validateVocabularyEditorDraft(document vocabulary.Document) error {
	if document.Revision >= vocabulary.MaxRevision {
		return vocabulary.ErrInvalid
	}
	candidate := cloneVocabularyDocument(document)
	candidate.Revision++
	return candidate.Validate()
}

func addPersonalHotword(document *vocabulary.Document, term string) error {
	if document == nil {
		return vocabulary.ErrInvalid
	}
	term = strings.TrimSpace(term)
	if term == "" || strings.Contains(term, "<|") {
		return vocabulary.ErrInvalid
	}
	candidate := cloneVocabularyDocument(*document)
	id := nextPersonalHotwordID(candidate)
	if id == "" {
		return vocabulary.ErrInvalid
	}
	candidate.Entries = append(candidate.Entries, vocabulary.Entry{
		ID: id, Scope: vocabulary.Global, Term: term, Hint: true, Replace: vocabulary.None,
		Priority: newPersonalHotwordPriority, Enabled: true,
	})
	if err := validateVocabularyEditorDraft(candidate); err != nil {
		return err
	}
	*document = candidate
	return nil
}

func deletePersonalHotword(document *vocabulary.Document, id string) bool {
	if document == nil {
		return false
	}
	for i, entry := range document.Entries {
		if entry.ID != id || !vocabularyEditorEntryEditable(entry) {
			continue
		}
		document.Entries = slices.Delete(document.Entries, i, i+1)
		return true
	}
	return false
}

func (s *shell) openVocabularyEditor(c *ui.Context, modelID string) {
	if s == nil {
		return
	}
	editor := &s.vocabularyEditor
	if editor.open && editor.modelID == modelID && (editor.loading || editor.draft != nil) {
		return
	}
	editor.open = true
	editor.loading = true
	editor.saving = false
	editor.modelID = modelID
	editor.original = nil
	editor.draft = nil
	editor.newTerm = ""
	editor.errorText = ""
	editor.sequence++
	sequence := editor.sequence
	if s.vocabulary == nil {
		editor.loading = false
		editor.errorText = "本地词库暂不可用，原设置保持不变"
		c.Invalidate()
		return
	}
	host := s.vocabulary
	postMain := editor.postMain
	go func() {
		document, err := host.snapshot()
		if postMain == nil {
			postMain = mygo.RunOnMain
		}
		postMain(func() {
			current := &s.vocabularyEditor
			if current.sequence != sequence || !current.open {
				return
			}
			current.loading = false
			if err != nil {
				current.errorText = "无法读取本地词库，原设置保持不变"
			} else {
				original := cloneVocabularyDocument(document)
				draft := cloneVocabularyDocument(document)
				current.original = &original
				current.draft = &draft
			}
			if s.window != nil {
				s.window.Invalidate()
			}
		})
	}()
	c.Invalidate()
}

func (s *shell) closeVocabularyEditor(c *ui.Context) {
	editor := &s.vocabularyEditor
	editor.sequence++
	editor.open = false
	editor.loading = false
	editor.saving = false
	editor.original = nil
	editor.draft = nil
	editor.newTerm = ""
	editor.errorText = ""
	c.Invalidate()
}

func (s *shell) saveVocabularyEditor(c *ui.Context) {
	editor := &s.vocabularyEditor
	if editor.draft == nil || editor.original == nil || editor.loading || editor.saving || !vocabularyEditorDirty(editor) {
		return
	}
	if vocabularyEditorHasPendingTerm(editor) {
		editor.errorText = "先点“添加”再保存；未添加的文字会留在输入框中"
		c.Invalidate()
		return
	}
	if s.vocabulary == nil || s.speechConfigurationBusy() {
		editor.errorText = "请结束当前语音操作后再保存"
		c.Invalidate()
		return
	}
	document := cloneVocabularyDocument(*editor.draft)
	if err := validateVocabularyEditorDraft(document); err != nil {
		editor.errorText = "词条设置无效，请检查热词后重试"
		c.Invalidate()
		return
	}
	host := s.vocabulary
	sequence := editor.sequence
	postMain := editor.postMain
	editor.saving = true
	editor.errorText = ""
	go func() {
		err := host.save(document)
		if postMain == nil {
			postMain = mygo.RunOnMain
		}
		postMain(func() {
			current := &s.vocabularyEditor
			if current.sequence != sequence || !current.open {
				return
			}
			current.saving = false
			if err != nil {
				current.errorText = "无法保存本地词库，草稿仍保留"
			} else {
				document.Revision++
				original := cloneVocabularyDocument(document)
				current.original = &original
				current.draft = nil
				current.open = false
				current.newTerm = ""
				current.errorText = ""
			}
			if s.window != nil {
				s.window.Invalidate()
			}
		})
	}()
	c.Invalidate()
}

func (s *shell) vocabularySettingsEntry(c *ui.Context, a appearance, tool *voiceTool, modelID string) {
	sectionLine(c, a)
	localASRSettingsRow(c).Children(func() {
		ui.Column(c).Grow(1).MinWidth(0).Gap(spaceXS).Children(func() {
			ui.Text(c, "个人热词").FontSize(a.fonts.body).FontWeight(600).FillWidth().MinWidth(0)
			localASRCaption(c, a, "为 Qwen 本机识别补充专名和术语")
		})
		disabled := s.vocabulary == nil || tool == nil || tool.busy || s.toolLoadFailed || s.speechConfigurationBusy()
		if appButton(c, a, "管理个人热词", disabled).Shrink(0).Clicked() {
			s.openVocabularyEditor(c, modelID)
		}
	})
}

func (s *shell) vocabularySettings(c *ui.Context, a appearance, tool *voiceTool, modelID string) {
	editor := &s.vocabularyEditor
	ui.Column(c).FillWidth().MinWidth(0).Gap(spaceSM).Children(func() {
		ui.Row(c).FillWidth().MinWidth(0).AlignItems(ui.Center).Gap(spaceSM).Children(func() {
			ui.Text(c, "个人热词").FontSize(a.fonts.title).FontWeight(600).Grow(1).MinWidth(0).Role(ui.RoleHeading).Level(3)
			if appButton(c, a, "返回模型详情", false).Shrink(0).Clicked() {
				s.closeVocabularyEditor(c)
			}
		})
		localASRCaption(c, a, "这里只显示通用热词。项目词、别名、替换规则与其他供应商的授权保持原样。")
		if editor.loading {
			ui.Text(c, "正在读取本地词库…").FontSize(a.fonts.caption).TextColor(a.theme.TextMuted).Role(ui.RoleStatus)
			return
		}
		if editor.draft == nil {
			if editor.errorText != "" {
				ui.Text(c, editor.errorText).FontSize(a.fonts.caption).TextColor(a.theme.Danger).Role(ui.RoleStatus)
			}
			ui.Row(c).FillWidth().Gap(spaceSM).Children(func() {
				if appButton(c, a, "重试读取", tool == nil || tool.busy || s.speechConfigurationBusy()).Clicked() {
					s.openVocabularyEditor(c, modelID)
				}
				if appButton(c, a, "取消", false).Clicked() {
					s.closeVocabularyEditor(c)
				}
			})
			return
		}
		document := editor.draft
		ui.Row(c).FillWidth().MinHeight(controlHeight).AlignItems(ui.Center).Gap(spaceSM).Children(func() {
			ui.Text(c, "词库总开关").FontSize(a.fonts.body).Grow(1).MinWidth(0)
			ui.Toggle(c, &document.Enabled, "").Label("词库总开关").Disabled(editor.saving || s.speechConfigurationBusy())
			label := "已关闭"
			if document.Enabled {
				label = "已开启"
			}
			ui.Text(c, label).FontSize(a.fonts.caption).TextColor(a.theme.TextMuted).Shrink(0)
		})
		localASRCaption(c, a, "总开关也会影响项目词及已获云端授权的词条。新增词默认仅用于本机。")
		if document.Enabled {
			limit := 30
			if modelID == "qwen3-asr-1-7b" {
				limit = 500
			}
			localASRCaption(c, a, fmt.Sprintf("保存后下次按键生效。MLX 最多用 %d 个词，GGUF 最多用 8 个词。项目词优先。", limit))
		} else {
			ui.Text(c, "总开关已关闭。打开并保存后，新词从下一次按键开始生效。").
				FontSize(a.fonts.caption).TextColor(a.theme.TextMuted).Role(ui.RoleStatus)
		}
		indices := make([]int, 0, len(document.Entries))
		for i, entry := range document.Entries {
			if vocabularyEditorEntryEditable(entry) {
				indices = append(indices, i)
			}
		}
		sortVocabularyEditorIndices(document.Entries, indices)
		if len(indices) == 0 {
			localASRCaption(c, a, "还没有本机通用热词。")
		}
		if len(indices) > 0 {
			localASRCaption(c, a, "勾选“百炼”并保存后，使用百炼北京默认接口的 Qwen 4 或 3.1 流式识别时，会发送该词。每次最多 8 个词。")
		}
		for _, index := range indices {
			entry := &document.Entries[index]
			localASRSettingsRow(c).Key("personal-hotword/" + entry.ID).Children(func() {
				ui.Text(c, entry.Term).FontSize(a.fonts.body).Grow(1).MinWidth(0)
				label := "启用"
				if entry.Enabled {
					label = "停用"
				}
				ui.Toggle(c, &entry.Enabled, label).Label("启用热词：" + entry.Term).Disabled(editor.saving || s.speechConfigurationBusy())
				allowed := slices.Contains(entry.Cloud, qwenLiveProvider.key)
				ui.Toggle(c, &allowed, "百炼").Label("允许百炼北京实时识别使用：" + entry.Term).Disabled(editor.saving || s.speechConfigurationBusy())
				if allowed && len(entry.Cloud) == 0 {
					entry.Cloud = []string{qwenLiveProvider.key}
				} else if !allowed && len(entry.Cloud) > 0 {
					entry.Cloud = nil
				}
				if appButton(c, a, "删除", editor.saving || s.speechConfigurationBusy()).Label("删除热词：" + entry.Term).Shrink(0).Clicked() {
					deletePersonalHotword(document, entry.ID)
					c.Invalidate()
				}
			})
		}
		ui.Row(c).FillWidth().MinWidth(0).AlignItems(ui.Center).Gap(spaceSM).Children(func() {
			ui.TextInput(c.Key("personal-hotword-new"), &editor.newTerm).Label("新增本地热词").
				Placeholder("输入一个词语").MaxLength(192).FontSize(a.fonts.body).MinHeight(controlHeight).
				FillWidth().MinWidth(0).Disabled(editor.saving)
			if appButton(c, a, "添加", editor.saving).Shrink(0).Clicked() {
				if err := addPersonalHotword(document, editor.newTerm); err != nil {
					editor.errorText = "热词格式不受支持，或与现有词条重复"
				} else {
					editor.newTerm = ""
					editor.errorText = ""
				}
				c.Invalidate()
			}
		})
		if editor.errorText != "" {
			ui.Text(c, editor.errorText).FontSize(a.fonts.caption).TextColor(a.theme.Danger).Role(ui.RoleStatus)
		}
		pendingTerm := vocabularyEditorHasPendingTerm(editor)
		if pendingTerm {
			ui.Text(c, "先点“添加”再保存。取消会放弃尚未添加的文字。").
				FontSize(a.fonts.caption).TextColor(a.theme.TextMuted).Role(ui.RoleStatus)
		}
		ui.Row(c).FillWidth().Justify(ui.End).Gap(spaceSM).Children(func() {
			if appButton(c, a, "取消", editor.saving).Shrink(0).Clicked() {
				s.closeVocabularyEditor(c)
			}
			if appButton(c, a, "保存", editor.loading || editor.saving || !vocabularyEditorDirty(editor) || pendingTerm || tool == nil || tool.busy || s.speechConfigurationBusy()).Shrink(0).Clicked() {
				s.saveVocabularyEditor(c)
			}
		})
	})
}

func sortVocabularyEditorIndices(entries []vocabulary.Entry, indices []int) {
	slices.SortStableFunc(indices, func(i, j int) int {
		left, right := entries[i], entries[j]
		if left.Priority > right.Priority {
			return -1
		}
		if left.Priority < right.Priority {
			return 1
		}
		return strings.Compare(left.ID, right.ID)
	})
}
