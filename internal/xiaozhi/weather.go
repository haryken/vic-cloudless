package xiaozhi

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const weatherSettingsPath = "/data/data/com.anki.victor/persistent/xiaozhi/weather.json"

// defaultWeatherAPIKey is used when the user chooses the built-in key or leaves
// a custom key empty. It is never returned to the web UI.
const defaultWeatherAPIKey = "403a79621d25f8fdee7c468bbd16b820"

type weatherSettings struct {
	Enabled bool   `json:"enabled"`
	KeyMode string `json:"key_mode"`
	APIKey  string `json:"api_key"`
}

func loadWeatherSettings() weatherSettings {
	cfg := weatherSettings{KeyMode: "default"}
	data, err := os.ReadFile(weatherSettingsPath)
	if err != nil {
		return cfg
	}
	_ = json.Unmarshal(data, &cfg)
	if cfg.KeyMode != "custom" {
		cfg.KeyMode = "default"
	}
	return cfg
}

func weatherSelfControlEnabled() bool {
	return loadWeatherSettings().Enabled
}

func weatherAPIKey(cfg weatherSettings) string {
	if cfg.KeyMode == "custom" {
		if key := strings.TrimSpace(cfg.APIKey); key != "" {
			return key
		}
	}
	return defaultWeatherAPIKey
}

func weatherToolDef() map[string]interface{} {
	return toolDef("self.vector.weather",
		"REQUIRED when the user asks about weather / thời tiết / dự báo / mưa / nắng / nhiệt độ / forecast. "+
			"Fetch OpenWeatherMap for the saved weather-forecast location, or for `location` if the user named a city. "+
			"Vector plays the weather animation with that data first. The tool returns after the animation finishes. "+
			"Then speak the returned summary. `when` is now, tomorrow, tonight, or afternoon.",
		map[string]interface{}{
			"location": map[string]interface{}{
				"type":        "string",
				"description": "City named by the user. Omit to use the location saved in bot settings.",
			},
			"when": map[string]interface{}{
				"type":        "string",
				"description": "now, tomorrow, tonight, or afternoon",
				"enum":        []string{"now", "tomorrow", "tonight", "afternoon"},
			},
		},
		nil)
}

type weatherJdoc struct {
	Jdoc struct {
		DefaultLocation  string `json:"default_location"`
		TempIsFahrenheit bool   `json:"temp_is_fahrenheit"`
	} `json:"jdoc"`
}

func weatherLocationAndUnits() (string, string) {
	data, err := os.ReadFile("/data/data/com.anki.victor/persistent/jdocs/vic.RobotSettings.json")
	if err != nil {
		return "", "C"
	}
	var doc weatherJdoc
	if json.Unmarshal(data, &doc) != nil {
		return "", "C"
	}
	units := "C"
	if doc.Jdoc.TempIsFahrenheit {
		units = "F"
	}
	return strings.TrimSpace(doc.Jdoc.DefaultLocation), units
}

func weatherHoursFromNow(when string) int {
	when = strings.ToLower(strings.TrimSpace(when))
	hours, _, _ := time.Now().Clock()
	switch when {
	case "afternoon", "this afternoon":
		if hours < 14 {
			return 14 - hours
		}
	case "tonight":
		if hours < 20 {
			return 20 - hours
		}
	case "tomorrow", "forecast":
		return 24 - hours + 9
	}
	return 0
}

func weatherConditionVI(condition string) string {
	switch condition {
	case "Thunderstorms":
		return "có giông"
	case "Rain":
		return "có mưa"
	case "Snow":
		return "có tuyết"
	case "Windy":
		return "có gió"
	case "Sunny":
		return "trời nắng"
	case "Stars":
		return "trời quang"
	case "Cloudy":
		return "nhiều mây"
	case "Cold":
		return "trời lạnh"
	default:
		return condition
	}
}

func weatherWhenVI(when string) string {
	switch strings.ToLower(strings.TrimSpace(when)) {
	case "tomorrow", "forecast":
		return "ngày mai"
	case "tonight":
		return "tối nay"
	case "afternoon", "this afternoon":
		return "chiều nay"
	default:
		return "hiện tại"
	}
}

func mapOpenWeatherCondition(code int, main string, dt, sunset int, pod string) string {
	switch {
	case code < 300:
		return "Thunderstorms"
	case code < 600:
		return "Rain"
	case code < 700:
		return "Snow"
	case code < 800:
		if main == "Mist" || main == "Fog" {
			return "Rain"
		}
		return "Windy"
	case code == 800:
		if pod == "n" {
			return "Stars"
		}
		if pod == "d" || sunset == 0 || dt < sunset {
			return "Sunny"
		}
		return "Stars"
	case code < 900:
		return "Cloudy"
	default:
		if main == "" {
			return "Cloudy"
		}
		return main
	}
}

func handleWeatherTool(args map[string]interface{}) (text string, intent string, params map[string]string, isError bool) {
	cfg := loadWeatherSettings()
	if !cfg.Enabled {
		return `{"error":"weather self-control is off"}`, "", nil, true
	}
	location, _ := args["location"].(string)
	location = strings.TrimSpace(location)
	saved, units := weatherLocationAndUnits()
	if location == "" {
		location = saved
	}
	if location == "" {
		return `{"error":"Chưa có vị trí. Hãy lưu vị trí trong Cài đặt bot."}`, "", nil, true
	}
	when, _ := args["when"].(string)
	hours := weatherHoursFromNow(when)
	key := weatherAPIKey(cfg)

	client := &http.Client{Timeout: 12 * time.Second}
	geoURL := "https://api.openweathermap.org/geo/1.0/direct?q=" + url.QueryEscape(location) + "&limit=1&appid=" + url.QueryEscape(key)
	geoResp, err := client.Get(geoURL)
	if err != nil {
		return fmt.Sprintf(`{"error":%q}`, "Không lấy được vị trí thời tiết: "+err.Error()), "", nil, true
	}
	defer geoResp.Body.Close()
	geoBody, _ := io.ReadAll(geoResp.Body)
	var geo []struct {
		Name string  `json:"name"`
		Lat  float64 `json:"lat"`
		Lon  float64 `json:"lon"`
	}
	if err := json.Unmarshal(geoBody, &geo); err != nil || len(geo) == 0 {
		return fmt.Sprintf(`{"error":%q}`, "Không tìm thấy vị trí "+location), "", nil, true
	}

	unitQuery := "metric"
	if units == "F" {
		unitQuery = "imperial"
	}
	lat := fmt.Sprintf("%f", geo[0].Lat)
	lon := fmt.Sprintf("%f", geo[0].Lon)
	weatherURL := "https://api.openweathermap.org/data/2.5/weather?lat=" + lat + "&lon=" + lon + "&units=" + unitQuery + "&appid=" + url.QueryEscape(key)
	if hours > 0 {
		weatherURL = "https://api.openweathermap.org/data/2.5/forecast?lat=" + lat + "&lon=" + lon + "&units=" + unitQuery + "&appid=" + url.QueryEscape(key)
	}
	wResp, err := client.Get(weatherURL)
	if err != nil {
		return fmt.Sprintf(`{"error":%q}`, "Không lấy được thời tiết: "+err.Error()), "", nil, true
	}
	defer wResp.Body.Close()
	wBody, _ := io.ReadAll(wResp.Body)
	if wResp.StatusCode != http.StatusOK {
		return fmt.Sprintf(`{"error":%q}`, "OpenWeatherMap trả lỗi"), "", nil, true
	}

	type weatherItem struct {
		Weather []struct {
			ID   int    `json:"id"`
			Main string `json:"main"`
		} `json:"weather"`
		Main struct {
			Temp float64 `json:"temp"`
		} `json:"main"`
		DT  int `json:"dt"`
		Sys struct {
			Sunset int    `json:"sunset"`
			Pod    string `json:"pod"`
		} `json:"sys"`
		Name string `json:"name"`
	}

	var item weatherItem
	if hours > 0 {
		var forecast struct {
			List []weatherItem `json:"list"`
		}
		if err := json.Unmarshal(wBody, &forecast); err != nil || len(forecast.List) == 0 {
			return `{"error":"Không đọc được dự báo thời tiết"}`, "", nil, true
		}
		idx := hours / 3
		if idx >= len(forecast.List) {
			idx = len(forecast.List) - 1
		}
		item = forecast.List[idx]
	} else if err := json.Unmarshal(wBody, &item); err != nil {
		return `{"error":"Không đọc được thời tiết"}`, "", nil, true
	}
	if len(item.Weather) == 0 {
		return `{"error":"OpenWeatherMap không trả điều kiện thời tiết"}`, "", nil, true
	}

	condition := mapOpenWeatherCondition(item.Weather[0].ID, item.Weather[0].Main, item.DT, item.Sys.Sunset, item.Sys.Pod)
	temp := fmt.Sprintf("%.0f", math.Round(item.Main.Temp))
	place := item.Name
	if place == "" {
		place = geo[0].Name
	}
	if place == "" {
		place = location
	}
	isForecast := "false"
	if hours > 0 {
		isForecast = "true"
	}
	dayOrNight := "D"
	if condition == "Stars" || item.Sys.Pod == "n" {
		dayOrNight = "N"
	}
	localTime := time.Unix(int64(item.DT), 0).Format(time.RFC850)
	params = map[string]string{
		"condition":                 condition,
		"is_forecast":               isForecast,
		"local_datetime":            localTime,
		"speakable_location_string": place,
		"temperature":               temp,
		"temperature_unit":          units,
		"day_or_night":              dayOrNight,
	}
	unitWord := "C"
	if units == "F" {
		unitWord = "F"
	}
	summary := fmt.Sprintf("Ở %s, %s: %s, %s độ %s.", place, weatherWhenVI(when), weatherConditionVI(condition), temp, unitWord)
	out, _ := json.Marshal(map[string]interface{}{
		"status":      "ok",
		"summary":     summary,
		"location":    place,
		"condition":   condition,
		"temperature": temp,
		"unit":        units,
		"forecast":    hours > 0,
	})
	return string(out), "intent_weather_extend", params, false
}
