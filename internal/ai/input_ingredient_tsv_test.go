package ai

import (
	"strings"
	"testing"
)

func TestInputIngredientsToTSV_UsesRegularPriceWhenSaleMissing(t *testing.T) {
	var buf strings.Builder
	err := InputIngredientsToTSV([]InputIngredient{{
		ProductID:    "item-1",
		AisleNumber:  "12",
		Brand:        "Acme",
		Description:  "Asparagus",
		Size:         "1 lb",
		PriceRegular: new(float32(4.99)),
		Grade:        &IngredientGrade{Score: 9, Reason: "test-grade-reason"},
	}}, &buf)
	if err != nil {
		t.Fatalf("InputIngredientsToTSV returned error: %v", err)
	}

	got := buf.String()
	if strings.Contains(got, "0.123456789") || strings.Contains(got, "text-embedding") || strings.Contains(got, "test-grade-reason") {
		t.Fatalf("grading metadata leaked into prompt: %s", got)
	}
	if !strings.Contains(got, "ProductId\tBrand\tDescription\tSize\tPriceRegular\tPriceSale") {
		t.Fatalf("expected TSV header, got %q", got)
	}
	if strings.Contains(got, "AisleNumber") || strings.Contains(got, "\t12\t") {
		t.Fatalf("did not expect aisle information in prompt TSV, got %q", got)
	}
	if !strings.Contains(got, "item-1\tAcme\tAsparagus\t1 lb\t4.99\t4.99") {
		t.Fatalf("expected regular price copied into sale column, got %q", got)
	}
}

func TestInputIngredientsToTSVSaleMethod(t *testing.T) {
	var buf strings.Builder
	err := InputIngredientsToTSV([]InputIngredient{
		{ProductID: "unknown", Description: "Chicken", Size: "1 lb"},
		{ProductID: "counter", Description: "Chicken", Size: "1 lb", SoldBy: "weight"},
		{ProductID: "pack", Description: "Chicken", Size: "1 lb", SoldBy: "unit"},
	}, &buf)
	if err != nil {
		t.Fatal(err)
	}
	const want = "ProductId\tBrand\tDescription\tSize\tPriceRegular\tPriceSale\tSoldBy\n" +
		"unknown\t\tChicken\t1 lb\t\t\t\n" +
		"counter\t\tChicken\t1 lb\t\t\tweight\n" +
		"pack\t\tChicken\t1 lb\t\t\tunit\n"
	if buf.String() != want {
		t.Fatalf("unexpected catalog: %q", buf.String())
	}
}
