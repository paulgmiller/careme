package ai

import (
	"encoding/csv"
	"fmt"
	"io"
	"slices"
)

// InputIngredientsToTSV writes only the ingredient information useful in AI prompts.
func InputIngredientsToTSV(ingredients []InputIngredient, w io.Writer) error {
	csvw := csv.NewWriter(w)
	csvw.Comma = '\t'
	header := []string{"ProductId", "Brand", "Description", "Size", "PriceRegular", "PriceSale"}
	includeSoldBy := slices.ContainsFunc(ingredients, func(i InputIngredient) bool { return i.SoldBy != "" })
	if includeSoldBy {
		header = append(header, "SoldBy")
	}
	if err := csvw.Write(header); err != nil {
		return err
	}
	for _, ingredient := range ingredients {
		priceSale := ingredient.PriceSale
		if priceSale == nil {
			priceSale = ingredient.PriceRegular
		}
		row := []string{
			ingredient.ProductID,
			ingredient.Brand,
			ingredient.Description,
			ingredient.Size,
			priceToString(ingredient.PriceRegular),
			priceToString(priceSale),
		}
		if includeSoldBy {
			row = append(row, ingredient.SoldBy)
		}
		if len(header) != len(row) {
			return fmt.Errorf("header and row length mismatch: %d vs %d", len(header), len(row))
		}
		if err := csvw.Write(row); err != nil {
			return err
		}
	}
	csvw.Flush()
	return csvw.Error()
}

func priceToString(price *float32) string {
	if price == nil {
		return ""
	}
	return fmt.Sprintf("%.2f", *price)
}
