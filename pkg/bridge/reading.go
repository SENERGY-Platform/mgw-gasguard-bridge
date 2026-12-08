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
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"

	"github.com/SENERGY-Platform/mgw-gasguard-bridge/pkg/gasguard"
)

// Reading is a meter reading in thousandths of a m³.
type Reading int64

var (
	thousand  = big.NewInt(1000)
	halfMilli = big.NewRat(1, 2000)
	one       = big.NewRat(1, 1)
)

// ParseCommand accepts a bare JSON number or a JSON string holding one, rounds half up to three decimals
// and checks 0 <= value <= maxReading on both the given and the rounded value.
func ParseCommand(payload []byte, maxReading *big.Rat) (Reading, error) {
	p := bytes.TrimSpace(payload)
	if len(p) == 0 {
		return 0, errors.New("empty payload")
	}
	s := string(p)
	if p[0] == '"' {
		if err := json.Unmarshal(p, &s); err != nil {
			return 0, fmt.Errorf("invalid JSON string: %w", err)
		}
	}
	v, ok := gasguard.ParseDecimal(s)
	if !ok {
		return 0, errors.New("not a plain decimal number")
	}
	if v.Sign() < 0 {
		return 0, errors.New("negative value")
	}
	if v.Cmp(maxReading) > 0 {
		return 0, errors.New("value above max_reading")
	}
	scaled := new(big.Rat).Mul(v, new(big.Rat).SetInt(thousand))
	r := roundHalfUp(scaled)
	if !r.IsInt64() {
		return 0, errors.New("value out of range")
	}
	reading := Reading(r.Int64())
	if reading.Rat().Cmp(maxReading) > 0 {
		return 0, errors.New("rounded value above max_reading")
	}
	return reading, nil
}

// roundHalfUp rounds a non-negative rational to the nearest integer, halves away from zero.
func roundHalfUp(x *big.Rat) *big.Int {
	num := new(big.Int).Mul(x.Num(), big.NewInt(2))
	num.Add(num, x.Denom())
	den := new(big.Int).Mul(x.Denom(), big.NewInt(2))
	return num.Quo(num, den)
}

func (r Reading) Rat() *big.Rat {
	return new(big.Rat).SetFrac(big.NewInt(int64(r)), thousand)
}

// String formats the reading as a plain decimal without exponent and without trailing zeros.
func (r Reading) String() string {
	s := fmt.Sprintf("%d.%03d", int64(r)/1000, int64(r)%1000)
	return strings.TrimSuffix(strings.TrimRight(s, "0"), ".")
}

// Number returns the reading as a JSON number.
func (r Reading) Number() json.Number {
	return json.Number(r.String())
}

// applied reports whether the read-back confirms the set. The device keeps counting, so the read-back may
// exceed the requested value by at most tolerance, and it may store the value at its pulse resolution cms,
// so it may fall short by up to cms. For a lowering the read-back must also fall below the old reading,
// otherwise an ignored set within the tolerance would look applied.
func applied(requested Reading, old, readBack, cms, tolerance *big.Rat) bool {
	v := requested.Rat()
	slack := halfMilli
	if cms != nil && cms.Cmp(halfMilli) > 0 && cms.Cmp(one) <= 0 {
		slack = cms
	}
	if readBack.Cmp(new(big.Rat).Sub(v, slack)) < 0 {
		return false
	}
	if new(big.Rat).Sub(readBack, v).Cmp(tolerance) > 0 {
		return false
	}
	if v.Cmp(old) < 0 && readBack.Cmp(old) >= 0 {
		return false
	}
	return true
}

// divisor returns round(1/cms), or false if cms is missing, not positive or the result is zero or does not fit.
func divisor(cms *big.Rat) (int64, bool) {
	if cms == nil || cms.Sign() <= 0 {
		return 0, false
	}
	n := roundHalfUp(new(big.Rat).Inv(cms))
	if n.Sign() <= 0 || !n.IsInt64() {
		return 0, false
	}
	return n.Int64(), true
}
