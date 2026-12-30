package render

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"golang.org/x/image/colornames"
)

// rgbColor is an opaque 8-bit RGB colour, matching Pillow's RGB tuples.
type rgbColor [3]uint8

func (c rgbColor) rgba() (uint8, uint8, uint8) {
	return c[0], c[1], c[2]
}

// parseColor mirrors the ImageColor.getrgb() inputs the upstream config is
// expected to carry: #rgb/#rgba/#rrggbb/#rrggbbaa, rgb()/rgba() and the SVG
// colour names. Invalid values return ok=false so the caller can fall back to
// the automatic accent.
func parseColor(input string) (rgbColor, bool) {
	s := strings.ToLower(strings.TrimSpace(input))
	if s == "" {
		return rgbColor{}, false
	}
	if strings.HasPrefix(s, "#") {
		hex := s[1:]
		switch len(hex) {
		case 3, 4:
			values := make([]uint8, len(hex))
			for i := 0; i < len(hex); i++ {
				v, err := strconv.ParseUint(string(hex[i]), 16, 8)
				if err != nil {
					return rgbColor{}, false
				}
				values[i] = uint8(v*16 + v)
			}
			return rgbColor{values[0], values[1], values[2]}, true
		case 6, 8:
			values := make([]uint8, 3)
			for i := 0; i < 3; i++ {
				v, err := strconv.ParseUint(hex[i*2:i*2+2], 16, 8)
				if err != nil {
					return rgbColor{}, false
				}
				values[i] = uint8(v)
			}
			return rgbColor{values[0], values[1], values[2]}, true
		default:
			return rgbColor{}, false
		}
	}
	if strings.HasPrefix(s, "rgb(") || strings.HasPrefix(s, "rgba(") {
		open := strings.IndexByte(s, '(')
		if open < 0 || !strings.HasSuffix(s, ")") {
			return rgbColor{}, false
		}
		inner := s[open+1 : len(s)-1]
		var parts []string
		if strings.Contains(inner, ",") {
			parts = strings.Split(inner, ",")
		} else if strings.Contains(inner, "/") {
			// CSS Color 4 syntax: rgb(255 0 0 / 50%).
			slash := strings.SplitN(inner, "/", 2)
			parts = strings.Fields(slash[0])
			parts = append(parts, strings.TrimSpace(slash[1]))
		} else {
			parts = strings.Fields(inner)
		}
		if len(parts) != 3 && len(parts) != 4 {
			return rgbColor{}, false
		}
		var out rgbColor
		for i := 0; i < 3; i++ {
			v, err := parseColorComponent(parts[i])
			if err != nil {
				return rgbColor{}, false
			}
			out[i] = v
		}
		if len(parts) == 4 {
			if _, err := parseColorComponent(parts[3]); err != nil {
				return rgbColor{}, false
			}
		}
		return out, true
	}
	if c, ok := colornames.Map[s]; ok {
		return rgbColor{c.R, c.G, c.B}, true
	}
	return rgbColor{}, false
}

func parseColorComponent(value string) (uint8, error) {
	value = strings.TrimSpace(value)
	percent := strings.HasSuffix(value, "%")
	if percent {
		value = strings.TrimSuffix(value, "%")
	}
	parsed, err := strconv.ParseFloat(value, 64)
	if err != nil {
		return 0, err
	}
	if percent {
		parsed = parsed * 255 / 100
	}
	if math.IsNaN(parsed) || math.IsInf(parsed, 0) {
		return 0, fmt.Errorf("invalid colour component")
	}
	if parsed < 0 {
		parsed = 0
	}
	if parsed > 255 {
		parsed = 255
	}
	return uint8(math.RoundToEven(parsed)), nil
}

// brighten is upstream's accent highlight: int(c * 1.45 + 28), capped at 255.
func brighten(color rgbColor) rgbColor {
	var out rgbColor
	for i := 0; i < 3; i++ {
		value := int(float64(color[i])*1.45 + 28)
		if value > 255 {
			value = 255
		}
		out[i] = uint8(value)
	}
	return out
}

// shadowAccent is upstream's shadow colour: round(accent * 0.28).
func shadowAccent(color rgbColor) rgbColor {
	var out rgbColor
	for i := 0; i < 3; i++ {
		out[i] = uint8(pyRound(float64(color[i]) * 0.28))
	}
	return out
}

// tintColor is the muted paper tint used when no explicit background colour is
// configured: round(c * 0.42 + 70) per channel.
func tintColor(accent rgbColor) rgbColor {
	var out rgbColor
	for i := 0; i < 3; i++ {
		out[i] = uint8(pyRound(float64(accent[i])*0.42 + 70))
	}
	return out
}
