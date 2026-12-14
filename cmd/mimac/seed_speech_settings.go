// [INPUT] Seed-ASR resource and authentication options.
// [OUTPUT] Localized labels for Seed-ASR settings controls.
// [POS] Host streaming cloud settings catalog.
package main

import "github.com/egoist/mygo/ui"

type seedSpeechResource struct {
	id, version, billing string
}

var seedSpeechResources = [...]seedSpeechResource{
	{"volc.seedasr.sauc.duration", "2.0", "小时版"},
	{"volc.seedasr.sauc.concurrent", "2.0", "并发版"},
	{"volc.bigasr.sauc.duration", "1.0", "小时版"},
	{"volc.bigasr.sauc.concurrent", "1.0", "并发版"},
}

func seedResourceSettings(c *ui.Context, a appearance, draft *openAISpeechSettingsDraft, busy bool, indicator *ui.Bitmap, showTopLine bool) {
	id := &draft.editing.seed.ResourceID
	var current seedSpeechResource
	if !draft.customModel {
		for _, resource := range seedSpeechResources {
			if *id == resource.id {
				current = resource
				break
			}
		}
	}
	version := current.version
	if version == "" {
		version = "自定义"
	}
	label := version
	if current.id != "" {
		label = "豆包 " + version
	}
	if showTopLine {
		sectionLine(c, a)
	}
	transcriptRow(c, a, "识别模型", func() {
		settingsMenuAccessory(c, a, label, "选择识别模型", busy, indicator, func(menu *ui.Menu) {
			for _, option := range []string{"2.0", "1.0", "自定义"} {
				if !menu.Item(option).Checked(option == version).Chosen() || option == version || busy {
					continue
				}
				draft.customModel = option == "自定义"
				if !draft.customModel {
					billing := current.billing
					if billing == "" {
						billing = "小时版"
					}
					for _, resource := range seedSpeechResources {
						if resource.version == option && resource.billing == billing {
							*id = resource.id
						}
					}
				}
				c.Invalidate()
			}
		})
	})
	if current.id == "" {
		transcriptField(c, a, "Resource ID", "输入计费资源 ID", id, 256, false, busy)
		return
	}
	sectionLine(c, a)
	transcriptRow(c, a, "计费资源", func() {
		settingsMenuAccessory(c, a, current.billing, "选择计费资源", busy, indicator, func(menu *ui.Menu) {
			for _, resource := range seedSpeechResources {
				if resource.version == current.version && menu.Item(resource.billing).Checked(resource.id == current.id).Chosen() && !busy {
					*id = resource.id
					c.Invalidate()
				}
			}
		})
	})
}
