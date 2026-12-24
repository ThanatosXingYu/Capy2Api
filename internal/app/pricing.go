package app

import (
	"strings"
	"time"
)

type tokenPrice struct {
	InputCacheMiss float64
	InputCacheHit  float64
	Output         float64
}

const usdToCNYRate = 7.2

var (
	deepSeekFlashPeakPrice    = tokenPrice{InputCacheMiss: 0.30, InputCacheHit: 0.006, Output: 1.20}
	deepSeekFlashOffPeakPrice = tokenPrice{InputCacheMiss: 0.15, InputCacheHit: 0.003, Output: 0.60}
	deepSeekProPeakPrice      = tokenPrice{InputCacheMiss: 1.32, InputCacheHit: 0.044, Output: 3.96}
	deepSeekProOffPeakPrice   = tokenPrice{InputCacheMiss: 0.66, InputCacheHit: 0.022, Output: 1.98}
)

var chinaPublicHolidays = map[string]struct{}{
	"2026-01-01": {}, "2026-01-02": {}, "2026-01-03": {},
	"2026-02-15": {}, "2026-02-16": {}, "2026-02-17": {}, "2026-02-18": {}, "2026-02-19": {},
	"2026-02-20": {}, "2026-02-21": {}, "2026-02-22": {}, "2026-02-23": {},
	"2026-04-04": {}, "2026-04-05": {}, "2026-04-06": {},
	"2026-05-01": {}, "2026-05-02": {}, "2026-05-03": {}, "2026-05-04": {}, "2026-05-05": {},
	"2026-06-19": {}, "2026-06-20": {}, "2026-06-21": {},
	"2026-09-25": {}, "2026-09-26": {}, "2026-09-27": {},
	"2026-10-01": {}, "2026-10-02": {}, "2026-10-03": {}, "2026-10-04": {}, "2026-10-05": {},
	"2026-10-06": {}, "2026-10-07": {},
}

func isDeepSeekPeak(timestamp time.Time) bool {
	utc := timestamp.UTC()
	if utc.Weekday() == time.Saturday || utc.Weekday() == time.Sunday {
		return false
	}
	if _, holiday := chinaPublicHolidays[utc.Format("2006-01-02")]; holiday {
		return false
	}
	hour := utc.Hour()
	return (hour >= 1 && hour < 4) || (hour >= 6 && hour < 10)
}

func deepSeekPriceForModel(model string) (tokenPrice, tokenPrice, bool) {
	normalized := strings.ToLower(strings.TrimSpace(model))
	if normalized == "" {
		return tokenPrice{}, tokenPrice{}, false
	}
	if strings.Contains(normalized, "deepseek-v4-pro") || strings.Contains(normalized, "deepseek-v4.1-pro") {
		return deepSeekProPeakPrice, deepSeekProOffPeakPrice, true
	}
	if strings.Contains(normalized, "deepseek-v4.1-flash") || strings.Contains(normalized, "deepseek-flash") || strings.Contains(normalized, "deepseek-v4-flash") {
		return deepSeekFlashPeakPrice, deepSeekFlashOffPeakPrice, true
	}
	return tokenPrice{}, tokenPrice{}, false
}

func tokenCostUSD(record UsageRecord, price tokenPrice) float64 {
	input := record.InputTokens
	if input < 0 {
		input = 0
	}
	output := record.OutputTokens
	if output < 0 {
		output = 0
	}
	cached := record.CachedTokens
	if cached < 0 {
		cached = 0
	}
	if cached > input {
		cached = input
	}
	miss := input - cached
	return (float64(miss)*price.InputCacheMiss + float64(cached)*price.InputCacheHit + float64(output)*price.Output) / 1_000_000
}

func estimateRequestCost(record UsageRecord, fallback map[string]tokenPrice) (float64, bool, bool) {
	model := strings.TrimSpace(record.UpstreamModel)
	if model == "" {
		model = strings.TrimSpace(record.Model)
	}
	if peakPrice, offPeakPrice, ok := deepSeekPriceForModel(model); ok {
		peak := isDeepSeekPeak(record.Timestamp)
		price := offPeakPrice
		if peak {
			price = peakPrice
		}
		return tokenCostUSD(record, price), peak, true
	}
	if price, ok := fallback[model]; ok {
		return tokenCostUSD(record, price), false, true
	}
	if price, ok := fallback[strings.TrimSpace(record.Model)]; ok {
		return tokenCostUSD(record, price), false, true
	}
	return 0, false, false
}

func estimateDeepSeekRequestCost(record UsageRecord) float64 {
	model := strings.TrimSpace(record.UpstreamModel)
	if model == "" {
		model = strings.TrimSpace(record.Model)
	}
	peakPrice, offPeakPrice, ok := deepSeekPriceForModel(model)
	if !ok {
		return 0
	}
	price := offPeakPrice
	if isDeepSeekPeak(record.Timestamp) {
		price = peakPrice
	}
	return tokenCostUSD(record, price)
}
