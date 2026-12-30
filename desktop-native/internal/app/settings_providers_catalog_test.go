package app

import (
	"encoding/json/v2"
	"slices"
	"testing"
	"time"

	"github.com/yetone/alma/desktop-native/internal/api"
)

func TestProvPreviewSurvivesReloadWithoutReplacingStoredModels(t *testing.T) {
	a := New()
	st := a.provState()
	p := api.ProvConfig{ID: "router", Type: "openrouter", AvailableModels: []provModel{{"id": "saved", "customHeaders": "{}"}}}
	st.mergeList([]api.ProvConfig{p})
	var result api.ProvModels
	if err := json.Unmarshal([]byte(`{"preview":true,"warning":"partial","models":[{"id":"draw","name":"Artist","capabilities":{"imageOutput":true}}]}`), &result); err != nil {
		t.Fatal(err)
	}
	a.provApplyFetchedModels(st, p.ID, &result)
	if len(a.toasts) != 1 || a.toasts[0].title != "partial" {
		t.Error("missing fetch warning")
	}
	if got := st.byID(p.ID).AvailableModels; len(got) != 1 || got[0]["customHeaders"] != "{}" {
		t.Errorf("preview replaced the list used for writes: %v", got)
	}
	st.mergeList([]api.ProvConfig{p})
	st.modelSearch = "artist"
	rows := st.provFiltered(st.byID(p.ID))
	if got := provBulkModelIDs(nil, rows, false); !slices.Equal(got, []string{"draw"}) {
		t.Errorf("selecting the search result after reload enables %v", got)
	}
	if st.provModelCount(st.byID(p.ID)) != 2 || !provBool(provMap(st.provCapsFor(p.ID, "draw")["capabilities"])["imageOutput"]) {
		t.Error("missing stored or preview model and its capabilities")
	}
	p.Models = []string{"draw"}
	st.mergeList([]api.ProvConfig{p})
	if len(st.provFiltered(st.byID(p.ID))) != 1 {
		t.Error("toggling a model lost the preview")
	}
	p.AvailableModels = []provModel{{"id": "chat"}}
	st.mergeList([]api.ProvConfig{p})
	if st.provCapsFor(p.ID, "draw") != nil || st.provCapsFor(p.ID, "chat") == nil || len(st.provFiltered(st.byID(p.ID))) != 0 {
		t.Error("new catalog did not retire the preview")
	}
}

func TestProvPreviewDoesNotLeakIntoOptionSaves(t *testing.T) {
	a := New()
	st := a.provState()
	p := api.ProvConfig{ID: "router", Type: "openrouter", AvailableModels: []provModel{{"id": "saved"}}}
	st.mergeList([]api.ProvConfig{p})
	a.provApplyFetchedModels(st, p.ID, &api.ProvModels{Preview: true, Models: []provModel{{"id": "draw"}, {"id": "other"}}})
	a.provOpenOptions(st, p.ID, st.provCapsFor(p.ID, "draw"))
	st.opts.caps["vision"] = true
	a.provSaveOptions(st)
	saved := st.byID(p.ID).AvailableModels
	if len(saved) != 2 || provMID(saved[0]) != "saved" || provMID(saved[1]) != "draw" || !provBool(provMap(saved[1]["capabilityOverrides"])["vision"]) {
		t.Fatalf("saving one preview model should not persist the others: %v", saved)
	}
	p.AvailableModels = saved
	st.mergeList([]api.ProvConfig{p})
	if st.provCapsFor(p.ID, "other") != nil {
		t.Error("an acknowledged catalog change left the preview active")
	}
}

func TestProvPreviewNeverEnablesACPModels(t *testing.T) {
	a := New()
	st := a.provState()
	st.mergeList([]api.ProvConfig{{ID: "agent", Type: "acp"}})
	var preview api.ProvModels
	if err := json.Unmarshal([]byte(`{"preview":true,"data":["a"]}`), &preview); err != nil {
		t.Fatal(err)
	}
	if ids := a.provApplyFetchedModels(st, "agent", &preview); ids != nil {
		t.Errorf("preview would enable %v", ids)
	}
	if ids := a.provApplyFetchedModels(st, "agent", &api.ProvModels{Data: []any{"b"}}); !slices.Equal(ids, []string{"b"}) || st.provModelCount(st.byID("agent")) != 1 {
		t.Errorf("complete fetch should replace preview and enable b, got %v", ids)
	}
}

func TestProvCatalogRefreshKeepsDetectionBehindOverrides(t *testing.T) {
	a := New()
	st := a.provState()
	p := api.ProvConfig{ID: "router", Type: "openrouter"}
	st.mergeList([]api.ProvConfig{p})
	a.provApplyFetchedModels(st, p.ID, &api.ProvModels{Models: []provModel{{
		"id": "m", "capabilities": provModel{"vision": false}, "autoDetectedCapabilities": provModel{"vision": true},
	}}})
	p.AvailableModels = []provModel{{"id": "m", "capabilities": provModel{"vision": false}, "capabilityOverrides": provModel{"vision": false}}}
	st.mergeList([]api.ProvConfig{p})
	a.provOpenOptions(st, p.ID, st.provCapsFor(p.ID, "m"))
	if !provBool(st.opts.auto["vision"]) || provBool(st.opts.caps["vision"]) {
		t.Errorf("lost detected default behind the override: %v, detected %v", st.opts.caps, st.opts.auto)
	}
	p.AvailableModels = []provModel{{"id": "m", "capabilities": provModel{"vision": true}}}
	st.mergeList([]api.ProvConfig{p})
	if !provBool(provMap(st.provCapsFor(p.ID, "m")["capabilities"])["vision"]) {
		t.Error("server removed the override but the badge is still off")
	}
}

func TestProvCatalogRefreshUpdatesBadgesAndOptionsAfterFetch(t *testing.T) {
	a := New()
	st := a.provState()
	p := api.ProvConfig{ID: "router", Type: "openrouter"}
	st.mergeList([]api.ProvConfig{p})
	a.provApplyFetchedModels(st, p.ID, &api.ProvModels{Models: []provModel{
		{"id": "m", "capabilities": provModel{"vision": true}, "autoDetectedCapabilities": provModel{"vision": true}},
		{"id": "manual", "isManual": true, "capabilities": provModel{"reasoning": true}, "autoDetectedCapabilities": provModel{"reasoning": true}},
		{"id": "gone"},
	}})
	p.AvailableModels = []provModel{{"id": "m", "capabilities": provModel{"vision": true}}, {"id": "manual", "isManual": true}, {"id": "gone"}}
	st.mergeList([]api.ProvConfig{p})
	st.byID(p.ID).Models = []string{"m"}
	st.updating[p.ID] = time.Now().Add(time.Minute)
	p.AvailableModels = []provModel{{"id": "m", "capabilities": provModel{"imageOutput": true}}, {"id": "manual", "isManual": true}, {"id": "new"}}
	st.mergeList([]api.ProvConfig{p})
	if !slices.Equal(st.byID(p.ID).Models, []string{"m"}) {
		t.Fatal("reload reverted optimistic selection")
	}
	delete(st.updating, p.ID)
	st.mergeList([]api.ProvConfig{p})
	if st.provCapsFor(p.ID, "gone") != nil || st.provCapsFor(p.ID, "new") == nil {
		t.Error("cached model IDs did not follow the server")
	}
	m := st.provCapsFor(p.ID, "m")
	if badges := provCapBadges(provMap(m["capabilities"])); len(badges) != 1 || badges[0].key != "image-gen" {
		t.Errorf("badges after refresh: %v", badges)
	}
	a.provOpenOptions(st, p.ID, m)
	if !provBool(st.opts.caps["imageOutput"]) || provBool(st.opts.caps["vision"]) || provBool(st.opts.auto["vision"]) {
		t.Errorf("stale options: %v, detected %v", st.opts.caps, st.opts.auto)
	}
	a.provOpenOptions(st, p.ID, st.provCapsFor(p.ID, "manual"))
	if !provBool(st.opts.auto["reasoning"]) || !provBool(st.opts.caps["reasoning"]) {
		t.Error("refresh discarded detection for an unchanged manual model")
	}
}
