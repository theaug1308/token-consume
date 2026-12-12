//go:build windows && !cli && !browser

package main

import "testing"

func TestNativeLayoutKeepsPrimaryActionsOnSmallScreens(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		width, height, scale int
	}{
		{"desktop", 1344, 861, 100},
		{"compact", 1104, 721, 100},
		{"laptop125", 1350, 700, 125},
		{"laptop150", 1900, 980, 150},
		{"small150", 1350, 700, 150},
		{"workarea150", 1340, 650, 150},
		{"desktop200", 1904, 1001, 200},
		{"wide200", 2400, 860, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ui := calcNativeLayout(tc.width, tc.height, tc.scale)
			if ui.TableW < ui.px(400) || ui.TableX+ui.TableW > ui.SidebarX-ui.px(8) {
				t.Fatalf("workspace is too narrow or overlaps configuration: %+v", ui)
			}
			for _, id := range []int{idURL, idModel, idWorkers, idKeys} {
				r := ui.field(id)
				if r.Left < int32(ui.SidebarX) || r.Right > int32(ui.SidebarX+ui.SidebarW) || r.Bottom > int32(ui.Height) {
					t.Fatalf("field %d is outside the configuration panel: %+v", id, r)
				}
			}
			buttonBottom := ui.PanelY + ui.px(ui.formY(542)+42)
			if buttonBottom > ui.PanelY+ui.PanelH-ui.px(12) {
				t.Fatalf("Start/Stop are outside the visible panel: %d > %d", buttonBottom, ui.PanelY+ui.PanelH)
			}
			if ui.LogY < ui.TableY+ui.TableH+ui.px(36) || ui.LogY+ui.LogH > ui.Height-ui.px(32) {
				t.Fatalf("activity pane overlaps another region: %+v", ui)
			}
		})
	}
}
