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

package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const devicesJson = `[{"topic":"gasguard/01","address":"192.168.4.1"},{"topic":"gasguard/02","address":"192.168.4.2:8080"}]`

var wantDevices = DeviceList{{Topic: "gasguard/01", Address: "192.168.4.1"}, {Topic: "gasguard/02", Address: "192.168.4.2:8080"}}

func TestDefaultsWithDevicesFromEnv(t *testing.T) {
	t.Setenv("DEVICES", devicesJson)
	cfg, err := Load("../../config.json")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(cfg.Devices, wantDevices) {
		t.Errorf("devices = %v", cfg.Devices)
	}
	if cfg.MqttBroker != "tcp://localhost:1883" || cfg.MqttClientId != "mgw-gasguard-bridge" || cfg.MqttUser != "" ||
		cfg.MqttPw.Value() != "" || cfg.GasguardPassword.Value() != "" ||
		time.Duration(cfg.HttpTimeout) != 90*time.Second || time.Duration(cfg.SettleTime) != 3*time.Second ||
		time.Duration(cfg.MaxCommandAge) != time.Minute || cfg.ApplyTolerance != 5 || cfg.MaxReading != 99999999 || !cfg.PublishLive || cfg.Debug {
		t.Errorf("unexpected defaults: %+v", cfg)
	}
}

func TestDefaultConfigWithoutDevicesIsRejected(t *testing.T) {
	if _, err := Load("../../config.json"); err == nil || !strings.Contains(err.Error(), "devices is empty") {
		t.Errorf("err = %v, want devices is empty", err)
	}
}

func TestEnvOverrides(t *testing.T) {
	t.Setenv("DEVICES", devicesJson)
	t.Setenv("MQTT_BROKER", "tcp://broker:1881")
	t.Setenv("MQTT_CLIENT_ID", "other")
	t.Setenv("MQTT_USER", "user")
	t.Setenv("MQTT_PW", "mqtt-secret")
	t.Setenv("GASGUARD_PASSWORD", "device-secret")
	t.Setenv("HTTP_TIMEOUT", "30s")
	t.Setenv("SETTLE_TIME", "500ms")
	t.Setenv("MAX_COMMAND_AGE", "20s")
	t.Setenv("APPLY_TOLERANCE", "0.5")
	t.Setenv("MAX_READING", "999999")
	t.Setenv("PUBLISH_LIVE", "false")
	t.Setenv("DEBUG", "true")
	cfg, err := Load("../../config.json")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MqttBroker != "tcp://broker:1881" || cfg.MqttClientId != "other" || cfg.MqttUser != "user" ||
		cfg.MqttPw.Value() != "mqtt-secret" || cfg.GasguardPassword.Value() != "device-secret" ||
		time.Duration(cfg.HttpTimeout) != 30*time.Second || time.Duration(cfg.SettleTime) != 500*time.Millisecond ||
		time.Duration(cfg.MaxCommandAge) != 20*time.Second || cfg.ApplyTolerance != 0.5 || cfg.MaxReading != 999999 || cfg.PublishLive || !cfg.Debug {
		t.Errorf("env overrides not applied: %+v", cfg)
	}
}

func TestDevicesAsJsonString(t *testing.T) {
	quoted, _ := json.Marshal(devicesJson)
	t.Run("file", func(t *testing.T) {
		cfg, err := Load(writeConfig(t, `{"devices": `+string(quoted)+`}`))
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(cfg.Devices, wantDevices) {
			t.Errorf("devices = %v", cfg.Devices)
		}
	})
	t.Run("env", func(t *testing.T) {
		t.Setenv("DEVICES", string(quoted))
		cfg, err := Load("../../config.json")
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(cfg.Devices, wantDevices) {
			t.Errorf("devices = %v", cfg.Devices)
		}
	})
}

func TestDevicesAsArrayInFile(t *testing.T) {
	cfg, err := Load(writeConfig(t, `{"devices": `+devicesJson+`}`))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(cfg.Devices, wantDevices) {
		t.Errorf("devices = %v", cfg.Devices)
	}
}

func TestRefuseInvalidConfig(t *testing.T) {
	cases := map[string]map[string]string{
		"duplicate topic":     {"DEVICES": `[{"topic":"gasguard/01","address":"192.168.4.1"},{"topic":"gasguard/01","address":"192.168.4.2"}]`},
		"duplicate address":   {"DEVICES": `[{"topic":"gasguard/01","address":"192.168.4.1"},{"topic":"gasguard/02","address":"192.168.4.1"}]`},
		"empty list":          {"DEVICES": `[]`},
		"not json":            {"DEVICES": `gasguard/01=192.168.4.1`},
		"empty topic":         {"DEVICES": `[{"topic":"","address":"192.168.4.1"}]`},
		"wildcard topic":      {"DEVICES": `[{"topic":"gasguard/+","address":"192.168.4.1"}]`},
		"trailing slash":      {"DEVICES": `[{"topic":"gasguard/","address":"192.168.4.1"}]`},
		"empty address":       {"DEVICES": `[{"topic":"gasguard/01","address":""}]`},
		"address with scheme": {"DEVICES": `[{"topic":"gasguard/01","address":"http://192.168.4.1"}]`},
		"address with path":   {"DEVICES": `[{"topic":"gasguard/01","address":"192.168.4.1/x"}]`},
		"address bad port":    {"DEVICES": `[{"topic":"gasguard/01","address":"192.168.4.1:x"}]`},
		"address empty port":  {"DEVICES": `[{"topic":"gasguard/01","address":"192.168.4.1:"}]`},
		"bad duration":        {"HTTP_TIMEOUT": "90"},
		"zero timeout":        {"HTTP_TIMEOUT": "0s"},
		"negative settle":     {"SETTLE_TIME": "-1s"},
		"bad settle":          {"SETTLE_TIME": "soon"},
		"zero command age":    {"MAX_COMMAND_AGE": "0s"},
		"bad command age":     {"MAX_COMMAND_AGE": "1 minute"},
		"negative tolerance":  {"APPLY_TOLERANCE": "-1"},
		"NaN tolerance":       {"APPLY_TOLERANCE": "NaN"},
		"zero max":            {"MAX_READING": "0"},
		"huge max":            {"MAX_READING": "1e13"},
		"empty broker":        {"MQTT_BROKER": " "},
	}
	for name, env := range cases {
		t.Run(name, func(t *testing.T) {
			t.Setenv("DEVICES", devicesJson)
			for k, v := range env {
				t.Setenv(k, v)
			}
			if _, err := Load("../../config.json"); err == nil {
				t.Error("config accepted")
			}
		})
	}
}

func TestBadDurationInFile(t *testing.T) {
	if _, err := Load(writeConfig(t, `{"devices": `+devicesJson+`, "settle_time": "3 seconds"}`)); err == nil {
		t.Error("config accepted")
	}
}

func TestSecretsMasked(t *testing.T) {
	t.Setenv("DEVICES", devicesJson)
	t.Setenv("MQTT_PW", "mqtt-secret")
	t.Setenv("GASGUARD_PASSWORD", "device-secret")
	cfg, err := Load("../../config.json")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(cfg)
	for _, out := range []string{fmt.Sprint(cfg), fmt.Sprintf("%+v", cfg), fmt.Sprintf("%v", cfg.GasguardPassword), string(b)} {
		if strings.Contains(out, "secret") {
			t.Errorf("secret visible: %s", out)
		}
	}
}

func writeConfig(t *testing.T, content string) string {
	t.Helper()
	base, err := os.ReadFile("../../config.json")
	if err != nil {
		t.Fatal(err)
	}
	var merged map[string]any
	if err := json.Unmarshal(base, &merged); err != nil {
		t.Fatal(err)
	}
	var override map[string]any
	if err := json.Unmarshal([]byte(content), &override); err != nil {
		t.Fatal(err)
	}
	for k, v := range override {
		merged[k] = v
	}
	out, _ := json.Marshal(merged)
	p := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(p, out, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}
