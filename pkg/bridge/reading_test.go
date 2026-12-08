/*
 * Copyright 2026 InfAI (CC SES)
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *    http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package bridge

import (
	"math/big"
	"testing"
)

func TestParseCommand(t *testing.T) {
	maxReading := big.NewRat(99999999, 1)
	valid := map[string]string{
		"100349.8":       "100349.8",
		`"100349.8"`:     "100349.8",
		" \n100349.8\t ": "100349.8",
		` "42" `:         "42",
		"0.001":          "0.001",
		"12345678":       "12345678",
		"0":              "0",
		"-0":             "0",
		"0.0005":         "0.001",
		"0.0004999":      "0",
		"1.0005":         "1.001",
		"2.675":          "2.675",
		"1.23456":        "1.235",
		"1e3":            "1000",
		"1E-3":           "0.001",
		"99999999":       "99999999",
		"99999999.0":     "99999999",
	}
	for in, want := range valid {
		r, err := ParseCommand([]byte(in), maxReading)
		if err != nil {
			t.Errorf("ParseCommand(%q) error %v", in, err)
			continue
		}
		if r.String() != want {
			t.Errorf("ParseCommand(%q) = %s, want %s", in, r.String(), want)
		}
	}
	invalid := []string{"", " ", "abc", "1,5", "-1", "-0.0001", "NaN", "Inf", "+Inf", "100000000", "99999999.0001",
		"1e9999", "0x1p3", "1_000", "+1", "01", ".5", "5.", `"1,5"`, `"abc"`, `" 1"`, `"1`, "null", "[1]", "1 2"}
	for _, in := range invalid {
		if r, err := ParseCommand([]byte(in), maxReading); err == nil {
			t.Errorf("ParseCommand(%q) = %s, want error", in, r.String())
		}
	}
}

func TestParseCommandRoundedAboveMax(t *testing.T) {
	maxReading := big.NewRat(100005, 10000) // 10.0005
	if r, err := ParseCommand([]byte("10.0005"), maxReading); err == nil {
		t.Errorf("got %s, want error because 10.001 exceeds the maximum", r.String())
	}
}

func TestReadingString(t *testing.T) {
	for r, want := range map[Reading]string{
		0:                "0",
		1:                "0.001",
		10:               "0.01",
		100349800:        "100349.8",
		12345678000:      "12345678",
		99999999999:      "99999999.999",
		1000000000000000: "1000000000000",
	} {
		if got := r.String(); got != want {
			t.Errorf("Reading(%d).String() = %s, want %s", int64(r), got, want)
		}
	}
}

func rat(s string) *big.Rat {
	r, ok := new(big.Rat).SetString(s)
	if !ok {
		panic(s)
	}
	return r
}

func TestApplied(t *testing.T) {
	tol := rat("5")
	for _, tc := range []struct {
		name          string
		requested     Reading
		old, readBack string
		want          bool
		cms           string
	}{
		{"exact raise", 200000, "100", "200", true, ""},
		{"raise with flow", 200000, "100", "200.3", true, ""},
		{"raise at tolerance", 200000, "100", "205", true, ""},
		{"raise above tolerance", 200000, "100", "205.001", false, ""},
		{"device kept old, below", 200000, "100", "100.2", false, ""},
		{"half milli below", 200000, "100", "199.9995", true, ""},
		{"just over half milli below", 200000, "100", "199.9994", false, ""},
		{"lowering applied", 100000, "102", "100.01", true, ""},
		{"lowering ignored within tolerance", 100000, "102", "102.05", false, ""},
		{"lowering ignored, read-back equals old", 100000, "102", "102", false, ""},
		{"same value", 100000, "100", "100", true, ""},
		{"lowering far, ignored", 100000, "200", "200", false, ""},
		{"stored at pulse resolution", 100349850, "100000", "100349.8", true, "0.1"},
		{"one pulse plus below", 100349850, "100000", "100349.7", false, "0.1"},
		{"exactly one pulse below", 100349850, "100000", "100349.75", true, "0.1"},
		{"no cms keeps half milli", 100349850, "100000", "100349.8", false, ""},
		{"cms above 1 ignored", 100349850, "100000", "100349", false, "2"},
		{"cms 1 used", 100349850, "100000", "100349", true, "1"},
		{"cms below half milli keeps half milli", 100349850, "100000", "100349.8494", false, "0.0001"},
		{"cms below half milli does not tighten the bound", 100349850, "100000", "100349.8496", true, "0.0001"},
		{"negative cms ignored", 100349850, "100000", "100349.8", false, "-0.1"},
		{"pulse slack does not override the lowering rule", 100000, "100.05", "100.05", false, "0.1"},
	} {
		var cms *big.Rat
		if tc.cms != "" {
			cms = rat(tc.cms)
		}
		if got := applied(tc.requested, rat(tc.old), rat(tc.readBack), cms, tol); got != tc.want {
			t.Errorf("%s: applied = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestDivisorValues(t *testing.T) {
	for in, want := range map[string]int64{"0.1": 10, "0.01": 100, "1": 1, "0.3": 3, "0.4": 3, "0.25": 4, "2": 1} {
		got, ok := divisor(rat(in))
		if !ok || got != want {
			t.Errorf("divisor(%s) = %d, %v, want %d", in, got, ok, want)
		}
	}
	for _, in := range []*big.Rat{nil, rat("0"), rat("-0.1"), rat("1e-30"), rat("3")} {
		if got, ok := divisor(in); ok {
			t.Errorf("divisor(%v) = %d, want none", in, got)
		}
	}
}
