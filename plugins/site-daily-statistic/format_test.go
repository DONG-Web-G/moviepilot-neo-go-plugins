package main

import (
	"math"
	"testing"
)

func TestFormatCompactSize(t *testing.T) {
	cases := []struct {
		in   int64
		want string
	}{
		{0, "0B"},
		{1, "1B"},
		{1023, "1023B"},
		{1024, "1.0K"},
		{1536, "1.5K"},
		{1024*1024 - 1, "1024.0K"},
		{1024 * 1024, "1.0M"},
		{1536 * 1024, "1.5M"},
		{1024 * 1024 * 1024, "1.0G"},
		{4 * gib, "4.0G"},
		{1024 * 1024 * 1024 * 1024, "1.0T"},
	}
	for _, tc := range cases {
		if got := formatCompactSize(tc.in); got != tc.want {
			t.Errorf("formatCompactSize(%d) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestFormatBonusRatioAndThousands(t *testing.T) {
	if got := formatBonus(0); got != "0.0" {
		t.Errorf("formatBonus(0)=%q", got)
	}
	if got := formatBonus(1234.56); got != "1,234.6" {
		t.Errorf("formatBonus(1234.56)=%q", got)
	}
	if got := formatBonus(1234567.8); got != "1,234,567.8" {
		t.Errorf("formatBonus(1234567.8)=%q", got)
	}
	if got := formatBonus(-1234.5); got != "-1,234.5" {
		t.Errorf("formatBonus(-1234.5)=%q", got)
	}
	if got := formatRatio(0); got != "0" {
		t.Errorf("formatRatio(0)=%q", got)
	}
	if got := formatRatio(1.5); got != "1.5" {
		t.Errorf("formatRatio(1.5)=%q", got)
	}
	if got := formatRatio(2); got != "2.0" {
		t.Errorf("formatRatio(2)=%q", got)
	}
	if got := formatRatio(0.85); got != "0.85" {
		t.Errorf("formatRatio(0.85)=%q", got)
	}
	if got := formatIntThousands(1234567); got != "1,234,567" {
		t.Errorf("formatIntThousands=%q", got)
	}
}

func TestGBAndTotal(t *testing.T) {
	if got := gb(0); got != 0 {
		t.Errorf("gb(0)=%v", got)
	}
	if got := gb(3 * gib); got != 3 {
		t.Errorf("gb(3GiB)=%v", got)
	}
	if got := gb(1536 * 1024 * 1024); got != 1.5 {
		t.Errorf("gb(1.5GiB)=%v", got)
	}
	if got := formatGBTotal(0, false); got != "0" {
		t.Errorf("formatGBTotal(no data)=%q", got)
	}
	if got := formatGBTotal(0, true); got != "0.0" {
		t.Errorf("formatGBTotal(zero with data)=%q", got)
	}
	if got := formatGBTotal(3.5, true); got != "3.5" {
		t.Errorf("formatGBTotal(3.5)=%q", got)
	}
	if got := formatGBTotal(3, true); got != "3.0" {
		t.Errorf("formatGBTotal(3)=%q", got)
	}
	if got := roundToEven(1.25, 1); math.Abs(got-1.2) > 1e-9 {
		t.Errorf("roundToEven(1.25,1)=%v, want 1.2", got)
	}
}
