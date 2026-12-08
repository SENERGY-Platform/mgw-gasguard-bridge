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
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/url"
	"os"
	"strings"
	"time"

	confighdl "github.com/SENERGY-Platform/go-service-base/config-hdl"
	"github.com/SENERGY-Platform/go-service-base/config-hdl/types"
	structlogger "github.com/SENERGY-Platform/go-service-base/struct-logger"
)

// MaxReadingLimit keeps every accepted value, in thousandths, far below 2^53, so it converts to and from float64 exactly.
const MaxReadingLimit = 1e12

type Device struct {
	Topic   string `json:"topic"`
	Address string `json:"address"`
}

// DeviceList accepts a JSON array or a JSON string that contains one, because module configs arrive as strings.
type DeviceList []Device

func (d *DeviceList) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) > 0 && b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		b = []byte(strings.TrimSpace(s))
	}
	var list []Device
	if err := json.Unmarshal(b, &list); err != nil {
		return fmt.Errorf("devices: %w", err)
	}
	*d = list
	return nil
}

type Config struct {
	MqttBroker       string         `json:"mqtt_broker" env_var:"MQTT_BROKER"`
	MqttClientId     string         `json:"mqtt_client_id" env_var:"MQTT_CLIENT_ID"`
	MqttUser         string         `json:"mqtt_user" env_var:"MQTT_USER"`
	MqttPw           types.Secret   `json:"mqtt_pw" env_var:"MQTT_PW"`
	Devices          DeviceList     `json:"devices" env_var:"DEVICES"`
	GasguardPassword types.Secret   `json:"gasguard_password" env_var:"GASGUARD_PASSWORD"`
	HttpTimeout      types.Duration `json:"http_timeout" env_var:"HTTP_TIMEOUT"`
	SettleTime       types.Duration `json:"settle_time" env_var:"SETTLE_TIME"`
	MaxCommandAge    types.Duration `json:"max_command_age" env_var:"MAX_COMMAND_AGE"`
	ApplyTolerance   float64        `json:"apply_tolerance" env_var:"APPLY_TOLERANCE"`
	MaxReading       float64        `json:"max_reading" env_var:"MAX_READING"`
	PublishLive      bool           `json:"publish_live" env_var:"PUBLISH_LIVE"`
	Debug            bool           `json:"debug" env_var:"DEBUG"`
}

// Load reads the json file at location, applies environment overrides and validates the result.
func Load(location string) (Config, error) {
	var cfg Config
	err := confighdl.Load(&cfg, nil, []confighdl.EnvTypeParser{types.SecretEnvTypeParser, types.DurationEnvTypeParser}, nil, location)
	if err != nil {
		return cfg, err
	}
	return cfg, cfg.Validate()
}

func (c Config) Validate() error {
	var errs []error
	if strings.TrimSpace(c.MqttBroker) == "" {
		errs = append(errs, errors.New("mqtt_broker is empty"))
	}
	if strings.TrimSpace(c.MqttClientId) == "" {
		errs = append(errs, errors.New("mqtt_client_id is empty"))
	}
	if time.Duration(c.HttpTimeout) <= 0 {
		errs = append(errs, fmt.Errorf("http_timeout must be positive, got %v", time.Duration(c.HttpTimeout)))
	}
	if time.Duration(c.SettleTime) < 0 {
		errs = append(errs, fmt.Errorf("settle_time must not be negative, got %v", time.Duration(c.SettleTime)))
	}
	if time.Duration(c.MaxCommandAge) <= 0 {
		errs = append(errs, fmt.Errorf("max_command_age must be positive, got %v", time.Duration(c.MaxCommandAge)))
	}
	if math.IsNaN(c.ApplyTolerance) || math.IsInf(c.ApplyTolerance, 0) || c.ApplyTolerance < 0 {
		errs = append(errs, fmt.Errorf("apply_tolerance must be a finite number >= 0, got %v", c.ApplyTolerance))
	}
	if math.IsNaN(c.MaxReading) || c.MaxReading <= 0 || c.MaxReading > MaxReadingLimit {
		errs = append(errs, fmt.Errorf("max_reading must be > 0 and <= %v, got %v", MaxReadingLimit, c.MaxReading))
	}
	if len(c.Devices) == 0 {
		errs = append(errs, errors.New("devices is empty"))
	}
	topics := map[string]bool{}
	addresses := map[string]bool{}
	for i, d := range c.Devices {
		if err := validateTopic(d.Topic); err != nil {
			errs = append(errs, fmt.Errorf("devices[%d]: %w", i, err))
		} else if topics[d.Topic] {
			errs = append(errs, fmt.Errorf("devices[%d]: duplicate topic %q", i, d.Topic))
		}
		topics[d.Topic] = true
		if err := validateAddress(d.Address); err != nil {
			errs = append(errs, fmt.Errorf("devices[%d]: %w", i, err))
		} else if addr := strings.ToLower(d.Address); addresses[addr] {
			// Two topics on one device would bypass the per-device serialization of commands.
			errs = append(errs, fmt.Errorf("devices[%d]: duplicate address %q", i, d.Address))
		} else {
			addresses[addr] = true
		}
	}
	return errors.Join(errs...)
}

func validateTopic(topic string) error {
	switch {
	case topic == "":
		return errors.New("topic is empty")
	case strings.ContainsAny(topic, "+#\x00") || strings.TrimSpace(topic) != topic:
		return fmt.Errorf("topic %q contains wildcards, NUL or surrounding whitespace", topic)
	case strings.HasPrefix(topic, "/") || strings.HasSuffix(topic, "/") || strings.Contains(topic, "//"):
		return fmt.Errorf("topic %q has an empty level", topic)
	}
	return nil
}

func validateAddress(address string) error {
	if address == "" {
		return errors.New("address is empty")
	}
	u, err := url.Parse("http://" + address)
	if err != nil || u.Host != address || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.Hostname() == "" || strings.HasSuffix(address, ":") {
		return fmt.Errorf("address %q must be host or host:port", address)
	}
	return nil
}

// NewLogger builds the service logger and installs it as slog default.
func NewLogger(debug bool) *slog.Logger {
	level := "info"
	if debug {
		level = "debug"
	}
	logger := structlogger.New(
		structlogger.Config{
			Handler:    structlogger.JsonHandlerSelector,
			Level:      level,
			TimeFormat: time.RFC3339Nano,
			TimeUtc:    true,
			AddMeta:    true,
		},
		os.Stdout,
		"github.com/SENERGY-Platform",
		"mgw-gasguard-bridge",
	)
	slog.SetDefault(logger)
	return logger
}
