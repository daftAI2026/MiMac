package main

import (
	"image"
	"os"
	"testing"

	"mimac.local/mimac/internal/devices"
)

func TestArtworkFailureFollowsProfileWithoutOverwritingMappingError(t *testing.T) {
	actualCalls := 0
	broken := devicePlugin{Profile: devices.Profile{ID: "broken"}, Artwork: func() (image.Image, error) {
		actualCalls++
		return nil, os.ErrNotExist
	}}
	plain := devicePlugin{Profile: devices.Profile{ID: "plain"}}
	// All four-step traces over profile selection, mapping errors and reopen.
	for trace := range 1 << 12 {
		actualCalls = 0
		calls, loaded := 0, false
		s := &shell{deviceProfiles: []devicePlugin{broken, plain}}
		for step := range 4 {
			op := (trace >> (3 * step)) & 7
			if op&4 != 0 {
				s.releaseSettingsAssets()
				loaded = false
			}
			plugin := s.deviceProfiles[op&1]
			s.selectedProfile = plugin.Profile.ID
			mapping := ""
			if op&2 != 0 {
				mapping = "无法读取按键配置，原文件已保留"
			}
			s.mappingError = mapping
			want := mapping
			failed := op&1 == 0
			if failed {
				if !loaded {
					calls++
					loaded = true
				}
				if want == "" {
					want = "遥控器外观无法加载"
				}
			}
			asset := s.loadModelArtwork(plugin)
			if asset.bitmap != nil || asset.failed != failed || s.mappingError != mapping ||
				s.mappingFooterError() != want || actualCalls != calls {
				t.Fatalf("trace=%03x step=%d asset=%+v footer=%q calls=%d want %q and %d calls",
					trace, step, asset, s.mappingFooterError(), actualCalls, want, calls)
			}
		}
	}
}

func TestSettingsReleaseRetiresFailedArtworkAndAllowsReload(t *testing.T) {
	calls := 0
	plugin := devicePlugin{Profile: devices.Profile{ID: "device"}, Artwork: func() (image.Image, error) {
		calls++
		return nil, os.ErrPermission
	}}
	s := &shell{deviceProfiles: []devicePlugin{plugin}, selectedProfile: "device"}
	s.loadModelArtwork(plugin)
	s.mappingError = "保存失败，仍使用原映射"
	s.releaseSettingsAssets()
	if s.modelAssets != nil || s.mappingFooterError() != s.mappingError {
		t.Fatal("window release retained artwork or discarded mapping state")
	}
	s.loadModelArtwork(plugin)
	if calls != 2 {
		t.Fatalf("next window did not reload artwork: calls=%d", calls)
	}
}
