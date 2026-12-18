package recipes

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

func shoppingAisleHeading(aisle string) string {
	aisle = strings.TrimSpace(aisle)
	if aisle == "" {
		return "Other items"
	}
	if _, err := strconv.Atoi(aisle); err == nil {
		return "Aisle " + aisle
	}
	if label, ok := knownShoppingAisleLabels[aisle]; ok {
		return label
	}
	// Some providers give category slugs instead of display aisle names.
	// Convert values like "fresh-vegetables" into a readable heading.
	parts := strings.Fields(strings.NewReplacer("-", " ", "_", " ").Replace(aisle))
	for i, part := range parts {
		parts[i] = strings.ToUpper(part[:1]) + part[1:]
	}
	return strings.Join(parts, " ")
}

var knownShoppingAisleLabels = map[string]string{
	"dairy-eggs":  "Dairy & eggs",
	"milk-cream":  "Milk & cream",
	"fresh-herbs": "Fresh herbs",
}

func compareShoppingAisles(a, b string) int {
	if a == "" && b == "" {
		return 0
	}
	if a == "" {
		return 1
	}
	if b == "" {
		return -1
	}
	aint, aerr := strconv.Atoi(a)
	bint, berr := strconv.Atoi(b)
	if aerr == nil && berr == nil {
		return cmp.Compare(aint, bint)
	}
	return cmp.Compare(a, b)
}

type shoppingPurchaseGroup struct {
	Aisle string
	Items []shoppingPurchaseItem
}

// A missing purchase estimate doesn't mean the shopper owns the ingredient.
func shoppingPurchaseGroupsForDisplay(groups []shoppingPurchaseGroup, locationID string) []shoppingPurchaseGroup {
	if groups == nil {
		return nil
	}
	result := make([]shoppingPurchaseGroup, 0, len(groups)+1)
	var pantry, check []shoppingPurchaseItem
	for _, group := range groups {
		var toBuy []shoppingPurchaseItem
		for _, item := range group.Items {
			switch {
			case fromPantry(item.Name):
				item.Buy = nil
				pantry = append(pantry, item)
			case item.Buy == nil && item.ProductID == "":
				check = append(check, item)
			default:
				toBuy = append(toBuy, item)
			}
		}
		if strings.HasPrefix(locationID, "wholefoods_") {
			toBuy = combineLooseVegetables(toBuy)
		}
		if len(toBuy) > 0 {
			heading := group.Aisle
			if heading == "" || heading == "Other items" {
				heading = "To buy"
			}
			result = append(result, shoppingPurchaseGroup{Aisle: heading, Items: toBuy})
		}
	}
	if len(check) > 0 {
		result = append(result, shoppingPurchaseGroup{Aisle: "Check at home", Items: check})
	}
	if len(pantry) > 0 {
		result = append(result, shoppingPurchaseGroup{Aisle: "Have at home", Items: pantry})
	}
	return result
}

// shoppingPurchasesForDisplay only sorts and groups prepared shopping items.
func shoppingPurchasesForDisplay(items []shoppingPurchaseItem) []shoppingPurchaseGroup {
	sorted := append([]shoppingPurchaseItem(nil), items...)
	slices.SortStableFunc(sorted, func(a, b shoppingPurchaseItem) int { return compareShoppingAisles(a.Aisle, b.Aisle) })
	groups := make([]shoppingPurchaseGroup, 0)
	for _, item := range sorted {
		heading := shoppingAisleHeading(item.Aisle)
		if len(groups) == 0 || groups[len(groups)-1].Aisle != heading {
			groups = append(groups, shoppingPurchaseGroup{Aisle: heading})
		}
		groups[len(groups)-1].Items = append(groups[len(groups)-1].Items, item)
	}
	return groups
}

// Whole Foods recipes can select different listings for the same vegetable.
// When a loose option exists, use the recipe weights, never rounded package counts.
func combineLooseVegetables(items []shoppingPurchaseItem) []shoppingPurchaseItem {
	type vegetable struct {
		loose   int
		indexes []int
		ounces  int
	}
	byName := map[string]*vegetable{}
	for i, item := range items {
		if item.Aisle != "fresh-vegetables" || (item.Size != "" && item.Size != "lb") {
			continue
		}
		fields := strings.Fields(item.Needed)
		if len(fields) != 2 || !slices.Contains([]string{"oz", "ounce", "ounces"}, fields[1]) {
			continue
		}
		oz, err := strconv.Atoi(fields[0])
		if err != nil || oz <= 0 {
			continue
		}
		name := strings.ToLower(strings.TrimSpace(item.Name))
		v := byName[name]
		if v == nil {
			v = &vegetable{loose: -1}
			byName[name] = v
		}
		if item.Size == "lb" {
			v.loose = i
		}
		v.indexes = append(v.indexes, i)
		v.ounces += oz
	}
	skip := make(map[int]bool)
	for _, v := range byName {
		if v.loose < 0 || len(v.indexes) < 2 {
			continue
		}
		item := items[v.loose]
		item.Needed = fmt.Sprintf("%d ounces", v.ounces)
		item.Buy = new(float64(v.ounces) / 16)
		items[v.indexes[0]] = item
		for _, i := range v.indexes[1:] {
			skip[i] = true
		}
	}
	result := items[:0]
	for i, item := range items {
		if !skip[i] {
			result = append(result, item)
		}
	}
	return result
}
