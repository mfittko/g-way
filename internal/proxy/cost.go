package proxy

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"time"
)

// modelPricesJSON comes from "make update-model-prices".
//
//go:embed model_prices.json
var modelPricesJSON []byte

var dateSuffix = regexp.MustCompile(`-\d{4}-\d{2}-\d{2}$`)

// modelPrices holds US dollars for one million tokens by model and token type.
type modelPrices struct {
	Date   time.Time
	Models map[string]map[string]float64
}

// loadModelPrices returns the built-in prices, in which each override replaces the whole entry of a model.
func loadModelPrices(overrides map[string]map[string]float64) (modelPrices, error) {
	var prices modelPrices
	if err := json.Unmarshal(modelPricesJSON, &prices); err != nil {
		return prices, fmt.Errorf("failed to parse the built-in model prices: %w", err)
	}
	maps.Copy(prices.Models, overrides)
	return prices, nil
}

// cost returns the estimate in US dollars. It returns false when the model or one of its token types has no price.
func (p modelPrices) cost(model string, counts map[string]int64) (float64, bool) {
	entry, ok := p.Models[model]
	if !ok {
		entry = p.Models[dateSuffix.ReplaceAllString(model, "")]
	}
	sum := 0.0
	for kind, count := range counts {
		price, ok := entry[kind]
		if !ok {
			return 0, false
		}
		sum += float64(count) * price
	}
	return sum / 1e6, true
}
