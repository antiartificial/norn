package main

import "testing"

func TestAppendedConstantPreservesExistingFootprint(t *testing.T) {
	old := sourceDeclarations("record.go", []byte("package p\nconst (\n A = iota\n B\n)\n"))
	next := sourceDeclarations("record.go", []byte("package p\nconst (\n A = iota\n B\n C\n)\n"))
	for key, value := range old {
		if next[key] != value {
			t.Fatalf("appending constant changed %s", key)
		}
	}
}

func TestInsertedIotaConstantChangesExistingFootprint(t *testing.T) {
	old := sourceDeclarations("record.go", []byte("package p\nconst (\n A = iota\n B\n)\n"))
	next := sourceDeclarations("record.go", []byte("package p\nconst (\n A = iota\n X\n B\n)\n"))
	if old["record.go:const:B"] == next["record.go:const:B"] {
		t.Fatal("missed shifted iota value")
	}
}

func TestWireTagChangeIsVisible(t *testing.T) {
	old := sourceDeclarations("record.go", []byte("package p\ntype Record struct { ID string `json:\"id\"` }"))
	next := sourceDeclarations("record.go", []byte("package p\ntype Record struct { ID string `json:\"identity\"` }"))
	if hash(old) == hash(next) {
		t.Fatal("missed changed wire encoding")
	}
}

func TestCatalogTypeComparisonIncludesExactJSONTagsAndTypes(t *testing.T) {
	got := astCatalogType("HEAD", catalogSourceType{"model.OperationReceipt", "model", "OperationReceipt", "v2/api/model/operation.go"})
	want := got
	want.Fields = append([]catalogField(nil), got.Fields...)
	for index := range want.Fields {
		if want.Fields[index].Name == "platform" {
			want.Fields[index].JSONTag = `json:"platform"`
		}
	}
	if sameCatalogType(got, want) {
		t.Fatal("catalog comparison ignored the source omitempty tag")
	}
	want = got
	want.Fields = append([]catalogField(nil), got.Fields...)
	for index := range want.Fields {
		if want.Fields[index].Name == "platform" {
			want.Fields[index].Type = "*model.OtherReceipt"
		}
	}
	if sameCatalogType(got, want) {
		t.Fatal("catalog comparison ignored the source field type")
	}
}

func TestOperationStatusCatalogValuesMatchGoConstants(t *testing.T) {
	want := []string{"canceled", "failed", "queued", "running", "succeeded"}
	if got := operationStatusValues("HEAD"); !sameStrings(got, want) {
		t.Fatalf("OperationStatus values = %v, want %v", got, want)
	}
}

func TestCatalogClosureRejectsMissingReferencedType(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("catalog closure accepted an uncataloged referenced type")
		}
	}()
	validateCatalogClosure(schemaCatalog{Types: []catalogType{
		{ID: "etcdstore.v3Record", Fields: []catalogField{{Name: "operation", Type: "model.Missing", JSONTag: `json:"operation"`}}},
		{ID: "fleet.CapacityPlan"}, {ID: "fleet.PlanRequest"},
		{ID: "model.Operation"}, {ID: "model.OperationReceipt"},
	}})
}

func TestTargetCatalogAcceptsOnlyOptionalPointerAdditions(t *testing.T) {
	old := catalogType{ID: "fleet.PlanRequest", Fields: []catalogField{{Name: "desired", Type: "*int", JSONTag: `json:"desired,omitempty"`}}}
	added := catalogField{Name: "protectedFleetApplyRule", Type: "*fleet.ProtectedFleetApplyRule", JSONTag: `json:"protectedFleetApplyRule,omitempty"`}
	target := catalogType{ID: old.ID, Fields: append(append([]catalogField(nil), old.Fields...), added)}
	catalog := schemaCatalog{TargetTypes: []catalogType{target}}
	if !targetCatalogTypeMatches(catalog, old.ID, old, target) {
		t.Fatal("rejected reviewed optional pointer addition")
	}
	for _, mutation := range []func(*catalogType){
		func(item *catalogType) { item.Fields[0].JSONTag = `json:"other,omitempty"` },
		func(item *catalogType) { item.Fields[1].Type = "fleet.ProtectedFleetApplyRule" },
		func(item *catalogType) { item.Fields[1].JSONTag = `json:"protectedFleetApplyRule"` },
		func(item *catalogType) { item.Fields = item.Fields[1:] },
	} {
		changed := catalogType{ID: target.ID, Fields: append([]catalogField(nil), target.Fields...)}
		mutation(&changed)
		if targetCatalogTypeMatches(schemaCatalog{TargetTypes: []catalogType{changed}}, old.ID, old, changed) {
			t.Fatal("accepted incompatible target field change")
		}
	}
}
