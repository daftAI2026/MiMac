// [INPUT] A vocabulary snapshot and explicit edits from General settings.
// [OUTPUT] Personal hotwords and explicit preset-specific grants saved through vocabularyHost.
// [POS] Shared vocabulary editor. Update CLAUDE.md with this contract.
package main

import (
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/localasr"
	"mimac.local/mimac/internal/vocabulary"
	"mimac.local/mimac/internal/voicetools"
)

const newPersonalHotwordPriority = 9

type vocabularyEditorState struct {
	open      bool
	loading   bool
	saving    bool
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

func (s *shell) openVocabularyEditor() {
	if s == nil {
		return
	}
	editor := &s.vocabularyEditor
	if editor.open && (editor.loading || editor.draft != nil) {
		return
	}
	editor.open = true
	editor.loading = true
	editor.saving = false

	editor.original = nil
	editor.draft = nil
	editor.newTerm = ""
	editor.errorText = ""
	editor.sequence++
	sequence := editor.sequence
	if s.vocabulary == nil {
		editor.loading = false
		editor.errorText = "本地词库暂不可用，原设置保持不变"
		s.invalidateSettingsModal()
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
			s.invalidateSettingsModal()
		})
	}()
	s.invalidateSettingsModal()
}

func (s *shell) resetVocabularyEditor() {
	e := &s.vocabularyEditor
	*e = vocabularyEditorState{sequence: e.sequence + 1, postMain: e.postMain}
}

func (s *shell) vocabularyFooter() settingsModalFooter {
	e := &s.vocabularyEditor
	f := settingsModalFooter{cancelLabel: "取消", cancelDisabled: e.saving, cancel: s.dismissSettingsModal}
	if e.draft != nil {
		f.primaryLabel = "保存"
		f.primaryDisabled = e.loading || e.saving || !vocabularyEditorDirty(e) || vocabularyEditorHasPendingTerm(e) || s.speechConfigurationBusy()
		f.primary = s.saveVocabularyEditor
	}
	return f
}

func (s *shell) saveVocabularyEditor() {
	defer s.invalidateSettingsModal()
	editor := &s.vocabularyEditor
	if editor.draft == nil || editor.original == nil || editor.loading || editor.saving || !vocabularyEditorDirty(editor) {
		return
	}
	if vocabularyEditorHasPendingTerm(editor) {
		editor.errorText = "先点“添加”再保存；未添加的文字会留在输入框中"
		return
	}
	if s.vocabulary == nil || s.speechConfigurationBusy() {
		editor.errorText = "请结束当前语音操作后再保存"
		return
	}
	document := cloneVocabularyDocument(*editor.draft)
	if err := validateVocabularyEditorDraft(document); err != nil {
		editor.errorText = "词条设置无效，请检查热词后重试"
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
				s.closeSettingsModal()
			}
			s.invalidateSettingsModal()
		})
	}()
}

// Describe only the active route. A different service may consume a different
// subset, and a saved word never implies permission to send it to a provider.
func vocabularyHintStatus(t *voiceTool) string {
	if t == nil || !t.active {
		return "尚未启用语音识别"
	}
	if t.busy || t.snapshot.State != voicetools.Ready {
		return "识别服务尚未就绪"
	}
	switch {
	case t.id == localASRToolID && managedQwen(t.local):
		id := t.local.ID
		v := t.variant(id)
		if n := localasr.MLXContextTermLimit(id); n > 0 && v.available() && v.model.MLX.BackendReady {
			return fmt.Sprintf("MLX 每段最多提示 %d 个词", n)
		}
		return fmt.Sprintf("GGUF 每段最多提示 %d 个词", ggufHotwordLimit)
	case t.id == openAISpeechToolID && t.cloud.provider == qwenLiveProvider && qwenHotwordTarget(t.cloud.batch):
		return "百炼北京每次最多接收 8 个已授权的词"
	default:
		return "当前识别服务不接收热词"
	}
}

func (s *shell) vocabularySettings(c *ui.Context, a appearance) {
	editor := &s.vocabularyEditor
	ui.Column(c).FillWidth().MinWidth(0).Gap(spaceSM).Children(func() {
		if editor.loading {
			ui.Text(c, "正在读取本地词库…").FontSize(a.fonts.caption).TextColor(a.theme.TextMuted).Role(ui.RoleStatus)
			return
		}
		if editor.draft == nil {
			if editor.errorText != "" {
				ui.Text(c, editor.errorText).FontSize(a.fonts.caption).TextColor(a.theme.Danger).Role(ui.RoleStatus)
			}
			ui.Row(c).FillWidth().Gap(spaceSM).Children(func() {
				if appButton(c, a, "重试读取", s.speechConfigurationBusy()).Clicked() {
					s.openVocabularyEditor()
				}
			})
			return
		}
		document := editor.draft
		settingsGroup(c, a, func() {
			localASRSettingsRow(c).Children(func() {
				ui.Text(c, "启用词库").FontSize(a.fonts.body).Grow(1).MinWidth(0)
				ui.Switch(c, &document.Enabled).Label("启用词库").Disabled(editor.saving || s.speechConfigurationBusy())
			})
		})
		if document.Enabled {
			settingsSheetNote(c, a, vocabularyHintStatus(s.selectedVoiceTool()))

		}
		indices := make([]int, 0, len(document.Entries))
		for i, entry := range document.Entries {
			if vocabularyEditorEntryEditable(entry) {
				indices = append(indices, i)
			}
		}
		sortVocabularyEditorIndices(document.Entries, indices)
		const cloudTitle = "允许发至百炼北京"
		enabledWidth := 3 * a.fonts.body
		cloudWidth := 8*a.fonts.caption + spaceSM
		actionWidth := 2*a.fonts.body + 2*(spaceMD+lineWidth)
		settingsGroup(c, a, func() {
			if len(indices) > 0 {
				localASRSettingsRow(c).Children(func() {
					ui.Text(c, "词语").FontSize(a.fonts.caption).TextColor(a.theme.TextMuted).Grow(1).MinWidth(0)
					ui.Text(c, "启用").FontSize(a.fonts.caption).TextColor(a.theme.TextMuted).Width(enabledWidth).TextAlign(ui.Center)
					ui.Text(c, cloudTitle).FontSize(a.fonts.caption).TextColor(a.theme.TextMuted).Width(cloudWidth).TextAlign(ui.Center)
					ui.Box(c).Width(actionWidth)
				})
				sectionLine(c, a)
			}
			for _, index := range indices {
				entry := &document.Entries[index]
				localASRSettingsRow(c).Key("personal-hotword/" + entry.ID).Children(func() {
					ui.Text(c, entry.Term).FontSize(a.fonts.body).Grow(1).MinWidth(0)
					ui.Checkbox(c, &entry.Enabled, "").Width(enabledWidth).MinHeight(controlHeight).Justify(ui.Center).Tooltip("启用热词").Label("启用热词：" + entry.Term).Disabled(editor.saving || s.speechConfigurationBusy())
					allowed := slices.Contains(entry.Cloud, qwenLiveProvider.key)
					ui.Checkbox(c, &allowed, "").Width(cloudWidth).MinHeight(controlHeight).Justify(ui.Center).Tooltip(cloudTitle).Label("允许百炼北京实时识别使用：" + entry.Term).Disabled(editor.saving || s.speechConfigurationBusy())
					if allowed && len(entry.Cloud) == 0 {
						entry.Cloud = []string{qwenLiveProvider.key}
					} else if !allowed && len(entry.Cloud) > 0 {
						entry.Cloud = nil
					}
					if appButton(c, a, "删除", editor.saving || s.speechConfigurationBusy()).Width(actionWidth).Label("删除热词：" + entry.Term).Shrink(0).Clicked() {
						deletePersonalHotword(document, entry.ID)
						c.Invalidate()
					}
				})
				sectionLine(c, a)
			}
			localASRSettingsRow(c).Children(func() {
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
		})
		if editor.errorText != "" {
			ui.Text(c, editor.errorText).FontSize(a.fonts.caption).TextColor(a.theme.Danger).Role(ui.RoleStatus)
		}
		pendingTerm := vocabularyEditorHasPendingTerm(editor)
		if pendingTerm {
			ui.Text(c, "先点“添加”再保存。").
				FontSize(a.fonts.caption).TextColor(a.theme.TextMuted).Role(ui.RoleStatus)
		}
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
