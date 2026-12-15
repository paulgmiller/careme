package boxofgood

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"careme/internal/ai"
	"golang.org/x/net/html"
)

type offer struct {
	Price     float32
	PriceHTML string
	OnSale    bool
}
type variant struct {
	offer
	ID      int
	Label   string
	InStock bool
}
type product struct {
	offer
	ID                              int
	Name, Brand, Variety, ShortDesc string
	CategoryList                    []string
	Available                       bool
	PriceID                         int
	Variations                      []variant
}

var (
	requested   = []string{"Vegetable", "Fruit", "Meat", "Dairy", "Bakery"}
	sizePattern = regexp.MustCompile(`(?i)\b\d+(?:\.\d+)?\s*(?:fl oz|oz|lbs?|kg|g|ml|pints?|quarts?|gallons?|count|pack)\b`)
	oldPrice    = regexp.MustCompile(`(?s)<del\b[^>]*>(.*?)</del>`)
	dollarPrice = regexp.MustCompile(`\$([\d,]+\.\d{2})`)
)

func parseCatalog(raw []byte) ([]ai.InputIngredient, error) {
	var products []product
	if err := json.Unmarshal(raw, &products); err != nil {
		return nil, err
	}
	var items []ai.InputIngredient
	seen := make(map[int]bool)
	found := make(map[string]bool)
	for _, p := range products {
		aisle := ""
		for _, category := range requested {
			for _, label := range p.CategoryList {
				if label == category {
					found[category] = true
					if aisle == "" {
						aisle = category
					}
				}
			}
		}
		if aisle == "" || !p.Available || seen[p.ID] {
			continue
		}
		if p.ID <= 0 || strings.TrimSpace(p.Name) == "" {
			return nil, fmt.Errorf("invalid product %d in %s", p.ID, aisle)
		}
		item, err := p.ingredient(aisle)
		if err != nil {
			return nil, err
		}
		seen[p.ID] = true
		items = append(items, item)
	}
	for _, category := range requested {
		if !found[category] {
			return nil, fmt.Errorf("catalog has no %s category", category)
		}
	}
	if len(items) == 0 {
		return nil, fmt.Errorf("catalog has no available groceries")
	}
	return items, nil
}

func (p product) ingredient(aisle string) (ai.InputIngredient, error) {
	price, size, id := p.offer, p.Variety, p.PriceID
	if len(p.Variations) > 0 {
		var selected *variant
		for i := range p.Variations {
			v := &p.Variations[i]
			if !v.InStock {
				continue
			}
			if v.ID == p.PriceID {
				selected = v
				break
			}
			if selected == nil || v.Price < selected.Price {
				selected = v
			}
		}
		if selected == nil {
			return ai.InputIngredient{}, fmt.Errorf("product %d has no available variant", p.ID)
		}
		price, size, id = selected.offer, selected.Label, selected.ID
	}
	if price.Price <= 0 {
		return ai.InputIngredient{}, fmt.Errorf("product %d has invalid price", p.ID)
	}
	if size == "" {
		size = sizePattern.FindString(p.Name)
		if size == "" {
			match := sizePattern.FindStringIndex(p.ShortDesc)
			if match != nil && match[0] == 0 {
				size = p.ShortDesc[:match[1]]
			}
		}
	}
	item := ai.InputIngredient{ProductID: strconv.Itoa(p.ID), Description: p.Name, Brand: p.Brand, Size: size, AisleNumber: aisle, Categories: p.CategoryList, PriceRegular: &price.Price}
	if id > 0 && id != p.ID {
		item.VariantID = strconv.Itoa(id)
	}
	if price.OnSale {
		if match := oldPrice.FindStringSubmatch(price.PriceHTML); match != nil {
			if amount := dollarPrice.FindStringSubmatch(html.UnescapeString(stripTags.ReplaceAllString(match[1], ""))); amount != nil {
				if regular, err := strconv.ParseFloat(strings.ReplaceAll(amount[1], ",", ""), 32); err == nil && float32(regular) > price.Price {
					original := float32(regular)
					item.PriceRegular, item.PriceSale = &original, &price.Price
				}
			}
		}
	}
	return ai.NormalizeInputIngredient(item), nil
}

var (
	stripTags = regexp.MustCompile(`<[^>]+>`)
	ordinal   = regexp.MustCompile(`(\d)(st|nd|rd|th)\b`)
)

const (
	familyBoxID   = "11523"
	familyBoxName = "Family Fruit, Veg & Salad"
)

func parseFamilyBox(raw []byte, now time.Time) ([]ai.InputIngredient, error) {
	doc, err := html.Parse(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	card := findNode(doc, func(n *html.Node) bool {
		return hasClass(n, "flex-child-box-grid") && findNode(n, func(child *html.Node) bool {
			return child.Data == "form" && attr(child, "action") == "/?add-to-cart="+familyBoxID
		}) != nil
	})
	if card == nil {
		return nil, fmt.Errorf("missing Family box %s", familyBoxID)
	}
	date := nodeText(findNode(card, func(n *html.Node) bool { return hasClass(n, "sol-box-grid-date") }))
	if err := validateMenuDate(date, now); err != nil {
		return nil, err
	}
	list := findNode(card, func(n *html.Node) bool { return hasClass(n, "sol-box-menu-items-list") })
	var items []ai.InputIngredient
	if list != nil {
		for row := list.FirstChild; row != nil; row = row.NextSibling {
			if !hasClass(row, "sol-box-menu-item") {
				continue
			}
			name := nodeText(findNode(row, func(n *html.Node) bool { return hasClass(n, "sol-box-menu-item__name") }))
			qty := nodeText(findNode(row, func(n *html.Node) bool { return hasClass(n, "sol-box-menu-item__qty") }))
			if name == "" || qty == "" {
				return nil, fmt.Errorf("incomplete Family box item")
			}
			items = append(items, ai.InputIngredient{ProductID: fmt.Sprintf("boxofgood_%s_%x", familyBoxID, sha256.Sum256([]byte(strings.ToLower(name)))), Description: name + " (Box of Good " + familyBoxName + ")", Size: qty, Categories: []string{"Produce", "Produce box"}, Grade: &ai.IngredientGrade{Score: 10, Reason: "Produce included in the weekly Box of Good Family box."}})
		}
	}
	if len(items) == 0 {
		return nil, fmt.Errorf("empty Family box ingredient list")
	}
	return items, nil
}

func validateMenuDate(date string, now time.Time) error {
	pacific, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		return err
	}
	today := now.In(pacific)
	today = time.Date(today.Year(), today.Month(), today.Day(), 0, 0, 0, 0, pacific)
	parts := strings.FieldsFunc(date, func(r rune) bool { return r == '–' || r == '—' || r == '-' })
	if len(parts) == 2 {
		for year := today.Year() - 1; year <= today.Year()+1; year++ {
			start, startErr := time.ParseInLocation("January 2 2006", ordinal.ReplaceAllString(strings.TrimSpace(parts[0]), "${1}")+" "+strconv.Itoa(year), pacific)
			end, endErr := time.ParseInLocation("January 2 2006", ordinal.ReplaceAllString(strings.TrimSpace(parts[1]), "${1}")+" "+strconv.Itoa(year), pacific)
			if startErr != nil || endErr != nil {
				break
			}
			if end.Before(start) {
				end = end.AddDate(1, 0, 0)
			}
			if !end.After(start.AddDate(0, 0, 7)) && !today.After(end) && !start.After(today.AddDate(0, 0, 7)) {
				return nil
			}
		}
	}
	return fmt.Errorf("invalid or expired Family box menu dates %q", date)
}

func findNode(n *html.Node, match func(*html.Node) bool) *html.Node {
	if match(n) {
		return n
	}
	for child := n.FirstChild; child != nil; child = child.NextSibling {
		if found := findNode(child, match); found != nil {
			return found
		}
	}
	return nil
}

func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

func hasClass(n *html.Node, class string) bool {
	for _, value := range strings.Fields(attr(n, "class")) {
		if value == class {
			return true
		}
	}
	return false
}

func nodeText(n *html.Node) string {
	if n == nil || hasClass(n, "sol-box-menu-item__local") {
		return ""
	}
	if n.Type == html.TextNode {
		return n.Data
	}
	var b strings.Builder
	for child := n.FirstChild; child != nil; child = child.NextSibling {
		b.WriteString(nodeText(child))
	}
	return strings.TrimSpace(b.String())
}
