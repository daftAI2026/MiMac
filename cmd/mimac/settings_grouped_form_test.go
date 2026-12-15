// [INPUT] Grouped settings rows and shared interaction tokens.
// [OUTPUT] Geometry and control-state regressions for grouped forms, credential controls and cloud feedback.
// [POS] Host UI component tests.
package main

import (
	"bytes"
	"fmt"
	"image/color"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"mimac.local/mimac/internal/adapters/volcasr"
	"mimac.local/mimac/internal/voicetools"
)

func TestCloudConnectionFeedbackDoesNotMoveDialogOrActions(t *testing.T) {
	for _, dark := range []bool{false, true} {
		for _, size := range []int{-1, 0, 1} {
			t.Run(fmt.Sprintf("dark=%t/size=%d", dark, size), func(t *testing.T) {
				a := appAppearance(dark, size)
				provider := openAIProvider
				selection, err := (cloudSpeechSettings{}).selection(t.TempDir(), provider)
				if err != nil {
					t.Fatal(err)
				}
				tool := &voiceTool{id: openAISpeechToolID}
				draft := &openAISpeechSettingsDraft{original: selection, editing: selection, providerLocked: true}
				s := &shell{
					openAISpeechDraft: draft,
					voiceToolsState:   voiceToolsState{tools: []*voiceTool{tool}},
					settingsState:     settingsState{settingsModalID: "cloud/" + provider.key},
				}
				s.cloudProviderStatuses = map[string]bool{}
				view := ui.NewTesterWith(func(c *ui.Context) { s.renderSettingsModal(c, a) },
					windowMinWidth, windowMinHeight, ui.TesterOptions{Dark: dark})
				bounds := func(role ui.Role, name string) ui.Rect {
					t.Helper()
					node, ok := view.AccessByRole(role, name)
					if !ok || node.Offscreen {
						t.Fatalf("%q missing or offscreen: %+v", name, node)
					}
					return node.Bounds
				}
				geometry := func() [5]ui.Rect {
					return [5]ui.Rect{
						bounds(ui.RoleDialog, cloudProviderDisplayName(provider)),
						bounds(ui.RoleTextField, "接口地址"),
						bounds(ui.RoleButton, "测试连接"),
						bounds(ui.RoleButton, "取消"),
						bounds(ui.RoleButton, "保存"),
					}
				}
				base := geometry()
				longFailure := strings.Repeat("模型或计费资源不可用，请检查供应商配置。", 5)
				for _, state := range []struct {
					stored bool
					probe  *cloudSpeechProbe
					result string
					failed bool
					want   string
				}{
					{},
					{stored: true, want: "已存入钥匙串"},
					{stored: true, probe: &cloudSpeechProbe{}, want: "正在测试…"},
					{stored: true, result: "连接成功 · 235 ms", want: "连接成功 · 235 ms"},
					{stored: true, result: longFailure, failed: true, want: longFailure},
				} {
					s.cloudProviderStatuses[provider.key] = state.stored
					draft.probe, draft.probeStatus, draft.probeFailed = state.probe, state.result, state.failed
					view.Frame()
					if got := geometry(); got != base {
						t.Fatalf("feedback %q moved dialog, form or actions: got %v, want %v", state.want, got, base)
					}
					if state.want == "" {
						if view.HasText("尚未存入钥匙串") || view.HasText("已存入钥匙串") {
							t.Fatal("the unsaved draft showed a credential status")
						}
						continue
					}
					status := bounds(ui.RoleStatus, state.want)
					test, cancel := base[2], base[3]
					if status.X < test.X+test.W || status.X > test.X+test.W+accessoryIconSize+2*spaceXS ||
						status.Y < test.Y || status.Y+status.H > test.Y+test.H || status.X+status.W > cancel.X {
						t.Fatalf("feedback %q is outside its footer slot: %v, test=%v cancel=%v", state.want, status, test, cancel)
					}
					if state.failed {
						view.Move(status.X+status.W/2, status.Y+status.H/2)
						view.Advance(time.Second)
						bounds(ui.RoleTooltip, "")
					}
				}
			})
		}
	}
}

func TestSettingsMenuAccessoryKeepsSelectionTrailingAndInteractive(t *testing.T) {
	for _, dark := range []bool{false, true} {
		t.Run(map[bool]string{false: "light", true: "dark"}[dark], func(t *testing.T) {
			a := appAppearance(dark, 0)
			selection := "中文、英语"
			view := ui.NewTesterWith(func(c *ui.Context) {
				settingsListGroup(c, a,
					func() { transcriptDescription(c, a, "适用语种", "边说边出字") },
					func() {
						settingsFormRow(c, a, "识别模型", func() {
							settingsMenuAccessory(c, a, selection, "选择识别模型", false, nil, func(menu *ui.Menu) {
								for _, option := range []string{"豆包 2.0", "自定义"} {
									if menu.Item(option).Checked(option == selection).Chosen() {
										selection = option
										c.Invalidate()
									}
								}
							})
						})
					},
				)
			}, 520, 120, ui.TesterOptions{Dark: dark})

			button, ok := view.AccessByRole(ui.RoleMenuButton, "选择识别模型")
			if !ok || button.Bounds.W >= 160 || button.Bounds.H < controlHeight {
				t.Fatalf("grouped accessory is missing or not adaptive: %+v", button)
			}
			readOnly, ok := view.AccessByRole(ui.RoleText, "边说边出字")
			if !ok || readOnly.Bounds.X+readOnly.Bounds.W < button.Bounds.X+button.Bounds.W-1 {
				t.Fatalf("read-only value is not aligned in the form control column: %+v", readOnly)
			}
			selected, ok := view.Find("中文、英语")
			if !ok || selected.X < button.Bounds.X || selected.X+selected.W > button.Bounds.X+button.Bounds.W-controlHeight+1 {
				t.Fatalf("selected value does not leave room for the trailing circular accessory: %+v button=%+v", selected, button.Bounds)
			}
			if button.Bounds.X+button.Bounds.W > 520-settingsRowInset+1 {
				t.Fatalf("menu accessory did not align to the trailing edge: %+v", button.Bounds)
			}

			if err := view.Click("选择识别模型"); err != nil {
				t.Fatal(err)
			}
			if got := view.Menu(); len(got) != 2 || got[0] != "豆包 2.0" || got[1] != "自定义" {
				t.Fatalf("accessory menu = %v", got)
			}
			if err := view.ChooseMenuItem("自定义"); err != nil {
				t.Fatal(err)
			}
			if selection != "自定义" || !view.HasText("自定义") {
				t.Fatalf("menu selection did not update the accessory: %q, %v", selection, view.Texts())
			}
		})
	}
}

func TestSettingsMenuAccessoryClampsLongSelectionToTrailingColumn(t *testing.T) {
	a := appAppearance(false, 0)
	value := strings.Repeat("点阵离线模型", 12)
	for _, width := range []int{340, 520} {
		view := ui.NewTester(func(c *ui.Context) {
			settingsListGroup(c, a, func() {
				settingsFormRow(c, a, "识别模型", func() {
					settingsMenuAccessory(c, a, value, "选择识别模型", false, nil, func(menu *ui.Menu) {
						menu.Item("保留当前模型")
					})
				})
			})
		}, width, 90)
		button, ok := view.AccessByRole(ui.RoleMenuButton, "选择识别模型")
		maxWidth := float32(width) - 2*settingsRowInset - labelColumnWidth - spaceLG
		if !ok || button.Bounds.W > maxWidth+1 || button.Bounds.W < maxWidth-1 || button.Bounds.X+button.Bounds.W > float32(width)-settingsRowInset+1 {
			t.Fatalf("width %d long selection did not clamp to its trailing column: max=%g button=%+v", width, maxWidth, button.Bounds)
		}
		if !view.HasText(value) {
			t.Fatalf("width %d dropped the full selected value from the adaptive accessory", width)
		}
	}
}

func TestSettingsAccessoryButtonShowsHoverAndPressFeedback(t *testing.T) {
	a := appAppearance(false, 0)
	view := ui.NewTester(func(c *ui.Context) {
		settingsListGroup(c, a, func() {
			settingsFormRow(c, a, "模型", func() {
				button := settingsAccessoryButton(c, a, "豆包 2.0", "选择识别模型", false, nil)
				button.Clicked()
			})
		})
	}, 520, 80)
	button, ok := view.AccessByRole(ui.RoleButton, "选择识别模型")
	if !ok {
		t.Fatal("grouped accessory is not exposed as a button")
	}
	pixel := func() color.RGBA {
		return view.Image().RGBAAt(int(button.Bounds.X+button.Bounds.W-controlHeight+3), int(button.Bounds.Y+button.Bounds.H/2))
	}
	idle := pixel()
	view.Move(button.Bounds.X+button.Bounds.W/2, button.Bounds.Y+button.Bounds.H/2)
	hover := pixel()
	if idle == hover {
		t.Fatal("menu accessory did not show hover feedback")
	}
	view.Press(button.Bounds.X+button.Bounds.W/2, button.Bounds.Y+button.Bounds.H/2)
	pressed := pixel()
	if hover == pressed {
		t.Fatalf("menu accessory did not show press feedback: hover=%v press=%v", hover, pressed)
	}
	view.Release(button.Bounds.X+button.Bounds.W/2, button.Bounds.Y+button.Bounds.H/2)
}

func TestCloudCredentialAndTextFieldsAdaptToModalWidth(t *testing.T) {
	widths := make(map[int]float32)
	for _, width := range []int{380, 520} {
		a := appAppearance(false, 0)
		var endpoint, key string
		s := &shell{}
		s.navigationSymbols = headlessSettingsSymbols(false, a.theme.TextMuted)
		view := ui.NewTester(func(c *ui.Context) {
			settingsListGroup(c, a,
				func() { transcriptInputRow(c, a, "接口地址", "输入 Base URL", &endpoint, 2048, false, false) },
				func() {
					s.transcriptCredentialRow(c, a, "API 密钥", "输入新密钥", &key, 4096, false, func() {}, false)
				},
			)
		}, width, 160)
		endpointField, ok := view.AccessByRole(ui.RoleTextField, "接口地址")
		if !ok || endpointField.Offscreen || endpointField.Bounds.W <= 0 {
			t.Fatalf("width %d has no adaptive endpoint field: %+v", width, endpointField)
		}
		keyField, ok := view.AccessByRole(ui.RoleTextField, "API 密钥")
		if !ok || keyField.Offscreen || keyField.Bounds.W < credentialInputMinWidth {
			t.Fatalf("width %d has no usable credential field: %+v", width, keyField)
		}
		reveal, ok := view.AccessByRole(ui.RoleButton, "显示 API 密钥")
		if !ok || reveal.Offscreen || reveal.Bounds.X < keyField.Bounds.X || reveal.Bounds.X+reveal.Bounds.W > keyField.Bounds.X+keyField.Bounds.W {
			t.Fatalf("width %d visibility control is outside its credential field: field=%+v control=%+v", width, keyField, reveal)
		}
		keyRight, endpointRight := keyField.Bounds.X+keyField.Bounds.W, endpointField.Bounds.X+endpointField.Bounds.W
		if keyRight < endpointRight-1 || keyRight > endpointRight+1 {
			t.Fatalf("width %d credential field edge does not align with other fields: endpoint=%+v credential=%+v", width, endpointField, keyField)
		}
		label, ok := view.AccessByRole(ui.RoleText, "接口地址")
		if !ok || endpointField.Bounds.X < label.Bounds.X+labelColumnWidth {
			t.Fatalf("width %d moved the endpoint field into the label column: label=%+v field=%+v", width, label, endpointField)
		}
		widths[width] = endpointField.Bounds.W
	}
	if widths[520] <= widths[380] {
		t.Fatalf("endpoint field did not grow with the modal: narrow=%g wide=%g", widths[380], widths[520])
	}
}

func TestSettingsSecretInputKeepsInteractionInsideField(t *testing.T) {
	for _, dark := range []bool{false, true} {
		for i, sizeName := range []string{"small", "standard", "large"} {
			themeName := map[bool]string{false: "light", true: "dark"}[dark]
			t.Run(themeName+"/"+sizeName, func(t *testing.T) {
				const label = "API 密钥"
				const action = "显示 " + label
				a := appAppearance(dark, i-1)
				var secret string
				var tint ui.Color
				view := ui.NewTesterWith(func(c *ui.Context) {
					c.SetTheme(&a.theme)
					ui.Column(c).Padding(spaceMD).Children(func() {
						settingsSecretInput(c, a, label, "", &secret, 4096, false, func() {}, false,
							func(_ string, color ui.Color) *ui.Bitmap {
								tint = color
								return nil
							})
					})
				}, 320, 80, ui.TesterOptions{Dark: dark})
				view.SetScale(2)
				field, fieldOK := view.AccessByRole(ui.RoleTextField, label)
				button, buttonOK := view.AccessByRole(ui.RoleButton, action)
				if !fieldOK || !buttonOK {
					t.Fatal("missing credential field or visibility button")
				}
				f, b := field.Bounds, button.Bounds
				top, bottom := b.Y-f.Y, f.Y+f.H-b.Y-b.H
				if b.W != b.H || top < spaceXS || bottom < spaceXS ||
					math.Abs(float64(top-bottom)) > 0.01 || f.X+f.W-b.X-b.W < spaceXS {
					t.Errorf("visibility button must be square and centered inside the trailing inset: field=%+v button=%+v", f, b)
				}

				// With no symbol bitmap, pointer states must leave the entire field unchanged.
				if tint != a.theme.TextMuted {
					t.Errorf("normal visibility symbol tint = %v, want %v", tint, a.theme.TextMuted)
				}
				idle := view.Image()
				x, y := b.X+b.W/2, b.Y+b.H/2
				view.Move(x, y)
				if tint != a.theme.Text {
					t.Errorf("hovered visibility symbol tint = %v, want %v", tint, a.theme.Text)
				}
				if !bytes.Equal(idle.Pix, view.Image().Pix) {
					t.Error("hover painted outside the symbol")
				}
				view.Press(x, y)
				if want := a.theme.Text.Alpha(0.7); tint != want {
					t.Errorf("pressed visibility symbol tint = %v, want %v", tint, want)
				}
				if !bytes.Equal(idle.Pix, view.Image().Pix) {
					t.Error("press painted outside the symbol")
				}
				view.CancelPress()
				view.Move(0, 0)
				view.Key(0, ui.KeyTab)
				view.Key(0, ui.KeyTab)
				// Dismiss the keyboard tooltip so only the focus stroke is compared.
				view.Key(0, ui.KeyEscape)
				if !view.Focused(action) {
					t.Fatal("Tab did not focus the visibility button")
				}
				focused := view.Image()
				changed := false
				for y := range focused.Bounds().Dy() {
					for x := range focused.Bounds().Dx() {
						if focused.RGBAAt(x, y) == idle.RGBAAt(x, y) {
							continue
						}
						changed = true
						if float32(x)/2 < b.X-0.5 || float32(x)/2 >= b.X+b.W+0.5 ||
							float32(y)/2 < b.Y-0.5 || float32(y)/2 >= b.Y+b.H+0.5 {
							t.Fatalf("focus stroke extends past the visibility button at pixel (%d, %d)", x, y)
						}
					}
				}
				if !changed {
					t.Error("keyboard focus did not paint a stroke")
				}
			})
		}
	}
}

func TestSettingsSecretInputKeepsInlineVisibilityActionForLongSecrets(t *testing.T) {
	a := appAppearance(false, 0)
	secret := strings.Repeat("synthetic-key-", 10)[:133]
	revealed, disabled, currentSymbol := false, false, ""
	var tint ui.Color
	view := ui.NewTester(func(c *ui.Context) {
		settingsListGroup(c, a, func() {
			settingsFormRow(c, a, "API 密钥", func() {
				settingsSecretInput(c, a, "API 密钥", "输入新密钥", &secret, 4096, revealed,
					func() { revealed = !revealed }, disabled, func(name string, color ui.Color) *ui.Bitmap {
						currentSymbol, tint = name, color
						return nil
					})
			})
		})
	}, 520, 90)
	field, fieldOK := view.AccessByRole(ui.RoleTextField, "API 密钥")
	button, buttonOK := view.AccessByRole(ui.RoleButton, "显示 API 密钥")
	if !fieldOK || !buttonOK || field.Offscreen || button.Offscreen || field.Bounds.W < credentialInputMinWidth ||
		button.Bounds.X < field.Bounds.X || button.Bounds.X+button.Bounds.W > field.Bounds.X+field.Bounds.W || currentSymbol != "eye.slash" {
		t.Fatalf("long secret field is missing its in-field hidden-state control: field=%+v button=%+v symbol=%q", field, button, currentSymbol)
	}
	x, y := button.Bounds.X+button.Bounds.W/2, button.Bounds.Y+button.Bounds.H/2
	view.Press(x, y)
	view.Release(x, y)
	if !revealed || currentSymbol != "eye" {
		t.Fatalf("credential visibility action did not reveal the secret and switch its symbol: revealed=%t symbol=%q", revealed, currentSymbol)
	}
	if _, ok := view.AccessByRole(ui.RoleButton, "隐藏 API 密钥"); !ok {
		t.Fatal("revealed credential control has no matching accessibility label")
	}
	disabled = true
	view.Frame()
	view.Press(x, y)
	view.Release(x, y)
	if tint != a.disabled || !revealed {
		t.Fatalf("disabled visibility control changed state or used the wrong tint: tint=%v revealed=%t", tint, revealed)
	}
}

func TestSeedAndCloudProviderFormsUseMenuAccessory(t *testing.T) {
	a := appAppearance(false, 0)
	var selected speechProvider
	seed := &openAISpeechSettingsDraft{editing: cloudSpeechSelection{seed: volcasr.Config{ResourceID: "volc.seedasr.sauc.duration"}}}
	view := ui.NewTester(func(c *ui.Context) {
		settingsListGroup(c, a,
			func() {
				speechProviderMenu(c, a, openAIProvider, false, nil, func(provider speechProvider) { selected = provider })
			},
			func() { seedResourceSettings(c, a, seed, false, nil, false) },
		)
	}, 520, 130)
	for _, label := range []string{"选择供应商", "选择识别模型", "选择计费资源"} {
		if _, ok := view.AccessByRole(ui.RoleMenuButton, label); !ok {
			t.Errorf("missing grouped menu accessory %q", label)
		}
	}
	if !view.HasText("豆包 2.0") || !view.HasText("小时版") {
		t.Fatalf("Seed selection labels are missing: %v", view.Texts())
	}
	if err := view.Click("选择供应商"); err != nil {
		t.Fatal(err)
	}
	if err := view.ChooseMenuItem("火山引擎"); err != nil {
		t.Fatal(err)
	}
	if selected != seedProvider {
		t.Fatalf("provider accessory selected %q, want Seed", selected.key)
	}
}

func TestAppleSpeechLocaleUsesGroupedMenuAccessory(t *testing.T) {
	prepareAppleSpeechSettingsTest(t, "en-US")
	tool := &voiceTool{id: appleSpeechToolID, name: "Apple 语音识别", active: true, snapshot: voicetools.Snapshot{State: voicetools.Ready}}
	s := &shell{voiceToolsState: voiceToolsState{tools: []*voiceTool{tool}}}
	a := appAppearance(false, 0)
	s.navigationSymbols = headlessSettingsSymbols(false, a.theme.TextMuted)
	view := ui.NewTester(func(c *ui.Context) { s.appleSpeechSettings(c, a, tool) }, 520, 240)
	button, ok := view.AccessByRole(ui.RoleButton, "选择 Apple 语音识别语言")
	if !ok || button.Bounds.W >= 360 || button.Bounds.H < controlHeight {
		t.Fatalf("Apple locale selector is not an adaptive grouped accessory: %+v", button)
	}
	if !view.HasText("English (United States) · 已安装") {
		t.Fatalf("Apple selector omitted the selected locale state: %v", view.Texts())
	}
}

func TestOfflineModelModalKeepsTrailingGroupedValues(t *testing.T) {
	userData := filepath.Join(t.TempDir(), "userdata")
	mygo.App.SetPath(mygo.PathUserData, userData)
	t.Cleanup(func() { mygo.App.SetPath(mygo.PathUserData, "") })
	a := appAppearance(false, 0)
	s := &shell{}
	view := ui.NewTester(func(c *ui.Context) { s.localASRModelSettings(c, a, nil, "whisper-tiny") }, 620, 520)
	if _, ok := view.AccessByRole(ui.RoleGroup, "离线模型详情"); !ok {
		t.Fatal("offline model values are not in an accessible grouped modal section")
	}
	model, ok := view.AccessByRole(ui.RoleText, "Whisper tiny")
	if !ok {
		t.Fatalf("offline model modal omitted its grouped model value: %v", view.Texts())
	}
	label, ok := view.AccessByRole(ui.RoleText, "模型")
	if !ok || model.Bounds.X < label.Bounds.X+labelColumnWidth {
		t.Fatalf("offline model value is not in the trailing form column: label=%+v value=%+v", label, model)
	}
	if !view.HasText("MiMac 推荐") || !view.HasText("32 MB") {
		t.Fatalf("offline model modal omitted read-only details: %v", view.Texts())
	}
}

func TestRecommendedOfflineCardBadgeUsesRoundedSurfaceFill(t *testing.T) {
	for _, dark := range []bool{false, true} {
		a := appAppearance(dark, 0)
		s := &shell{}
		s.navigationSymbols = headlessSettingsSymbols(dark, a.theme.TextMuted)
		model := voicetools.ModelChoice{ID: "sherpa-parakeet-tdt-v3", Name: "Parakeet TDT 0.6B v3"}
		view := ui.NewTesterWith(func(c *ui.Context) { s.localASRModelCard(c, a, &voiceTool{id: localASRToolID}, model) }, 360, 120, ui.TesterOptions{Dark: dark})
		badge, ok := view.AccessByRole(ui.RoleStatus, "推荐")
		if !ok {
			t.Fatalf("dark=%t offline recommendation has no status badge", dark)
		}
		info, ok := view.AccessByRole(ui.RoleButton, "查看"+model.Name+"详情")
		if !ok || badge.Bounds.X+badge.Bounds.W > info.Bounds.X || badge.Bounds.Y >= info.Bounds.Y+info.Bounds.H || badge.Bounds.Y+badge.Bounds.H <= info.Bounds.Y {
			t.Fatalf("dark=%t recommendation moved from the model name: badge=%+v details=%+v", dark, badge.Bounds, info.Bounds)
		}
		image := view.Image()
		fill := image.RGBAAt(int(badge.Bounds.X+badge.Bounds.W/2), int(badge.Bounds.Y+1))
		want := color.RGBA{R: a.theme.SurfaceHover.R, G: a.theme.SurfaceHover.G, B: a.theme.SurfaceHover.B, A: a.theme.SurfaceHover.A}
		if fill != want {
			t.Fatalf("dark=%t badge fill = %v, want SurfaceHover %v", dark, fill, want)
		}
	}
}
