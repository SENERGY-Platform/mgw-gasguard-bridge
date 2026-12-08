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

package main

import (
	"context"
	"flag"
	"os"
	"os/signal"
	"syscall"

	"github.com/SENERGY-Platform/mgw-gasguard-bridge/pkg/bridge"
	"github.com/SENERGY-Platform/mgw-gasguard-bridge/pkg/config"
	"github.com/SENERGY-Platform/mgw-gasguard-bridge/pkg/mqtt"
)

func main() {
	configLocation := flag.String("config", "config.json", "configuration file")
	flag.Parse()

	cfg, err := config.Load(*configLocation)
	logger := config.NewLogger(cfg.Debug)
	if err != nil {
		logger.Error("invalid configuration", "error", err)
		os.Exit(1)
	}
	devices := make([]string, 0, len(cfg.Devices))
	for _, d := range cfg.Devices {
		devices = append(devices, d.Topic+"="+d.Address)
	}
	logger.Info("starting",
		"mqtt_broker", cfg.MqttBroker,
		"mqtt_client_id", cfg.MqttClientId,
		"devices", devices,
		"gasguard_password_set", cfg.GasguardPassword.Value() != "",
		"settle_time", cfg.SettleTime,
		"http_timeout", cfg.HttpTimeout,
		"max_command_age", cfg.MaxCommandAge,
		"apply_tolerance", cfg.ApplyTolerance,
		"max_reading", cfg.MaxReading,
		"publish_live", cfg.PublishLive,
	)

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	fatal := make(chan error, 1)
	// b is assigned before Connect, and the handler cannot run before Connect.
	var b *bridge.Bridge
	client := mqtt.New(cfg.MqttBroker, cfg.MqttClientId, cfg.MqttUser, cfg.MqttPw.Value(), commandTopics(cfg), func(topic string, retained bool, payload []byte) {
		b.HandleMessage(topic, retained, payload)
	}, logger, fatal)
	b = bridge.New(client, bridge.SettingsFromConfig(cfg), cfg.Devices, logger)
	b.Run(ctx)

	if err := client.Connect(); err != nil {
		logger.Error("startup failed", "error", err)
		os.Exit(1)
	}
	select {
	case <-ctx.Done():
		logger.Info("shutting down")
		client.Disconnect()
	case err := <-fatal:
		logger.Error("mqtt subscription failed", "error", err)
		client.Disconnect()
		os.Exit(1)
	}
}

func commandTopics(cfg config.Config) []string {
	topics := make([]string, 0, len(cfg.Devices))
	for _, d := range cfg.Devices {
		topics = append(topics, d.Topic+bridge.CommandSuffix)
	}
	return topics
}
