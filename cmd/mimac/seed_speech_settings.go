// [INPUT] Seed-ASR resource and billing options.
// [OUTPUT] Model and billing choices backed by the selected resource ID.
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

func seedResourceByID(id string) seedSpeechResource {
	for _, resource := range seedSpeechResources {
		if resource.id == id {
			return resource
		}
	}
	return seedSpeechResource{}
}

func seedResourceSettings(c *ui.Context, a appearance, draft *openAISpeechSettingsDraft, busy bool, indicator *ui.Bitmap, showTopLine bool) {
	id := &draft.editing.seed.ResourceID
	var current seedSpeechResource
	if !draft.customModel {
		current = seedResourceByID(*id)
	}
	if showTopLine {
		sectionLine(c, a)
	}
	transcriptRow(c, a, "识别模型", func() {
		settingsMenuAccessory(c, a, current.modelLabels().compact, "选择识别模型", busy, indicator, func(menu *ui.Menu) {
			billing := current.billing
			if billing == "" {
				billing = "小时版"
			}
			for _, resource := range seedSpeechResources {
				if resource.billing != billing {
					continue
				}
				if menu.Item(resource.modelLabels().full).Checked(resource.id == current.id).Chosen() && !busy {
					*id, draft.customModel = resource.id, false
					c.Invalidate()
				}
			}
			if menu.Item("自定义资源").Checked(current.id == "").Chosen() && !busy {
				draft.customModel = true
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
