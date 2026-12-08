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
	"context"
	"encoding/json"
	"log/slog"
	"math/big"
	"time"

	"github.com/SENERGY-Platform/mgw-gasguard-bridge/pkg/config"
	"github.com/SENERGY-Platform/mgw-gasguard-bridge/pkg/gasguard"
)

const (
	CommandSuffix  = "/cmnd/GasStand"
	ResponseSuffix = "/stat/GasStand"
	EventSuffix    = "/KORREKTUR"
	LiveSuffix     = "/live"

	publishQos = 2
	queueSize  = 16
)

// Publisher is the part of the MQTT client the bridge needs.
type Publisher interface {
	Publish(topic string, qos byte, retained bool, payload []byte) error
}

type Settings struct {
	Password       string
	HttpTimeout    time.Duration
	SettleTime     time.Duration
	ApplyTolerance float64
	MaxReading     float64
	MaxCommandAge  time.Duration
	PublishLive    bool
	GetAttempts    int
	GetRetryDelay  time.Duration
}

func SettingsFromConfig(c config.Config) Settings {
	return Settings{
		Password:       c.GasguardPassword.Value(),
		HttpTimeout:    time.Duration(c.HttpTimeout),
		SettleTime:     time.Duration(c.SettleTime),
		ApplyTolerance: c.ApplyTolerance,
		MaxReading:     c.MaxReading,
		MaxCommandAge:  time.Duration(c.MaxCommandAge),
		PublishLive:    c.PublishLive,
		GetAttempts:    3,
		GetRetryDelay:  2 * time.Second,
	}
}

type device struct {
	topic   string
	address string
	client  *gasguard.Client
	// queue holds accepted commands; one worker per device drains it, so commands run one at a time and in arrival order.
	queue chan command
}

type command struct {
	value Reading
	// received carries a monotonic clock reading, so the age check is immune to wall clock jumps.
	received time.Time
}

type Bridge struct {
	pub        Publisher
	settings   Settings
	tolerance  *big.Rat
	maxReading *big.Rat
	devices    map[string]*device // by command topic
	logger     *slog.Logger
	// done is called after each executed command; tests use it to wait.
	done func(topic string, ok bool)
}

func New(pub Publisher, settings Settings, devices []config.Device, logger *slog.Logger) *Bridge {
	b := &Bridge{
		pub:        pub,
		settings:   settings,
		tolerance:  new(big.Rat).SetFloat64(settings.ApplyTolerance),
		maxReading: new(big.Rat).SetFloat64(settings.MaxReading),
		devices:    map[string]*device{},
		logger:     logger,
	}
	for _, d := range devices {
		b.devices[d.Topic+CommandSuffix] = &device{
			topic:   d.Topic,
			address: d.Address,
			client:  gasguard.NewClient(d.Address, settings.HttpTimeout),
			queue:   make(chan command, queueSize),
		}
	}
	return b
}

func (b *Bridge) CommandTopics() []string {
	topics := make([]string, 0, len(b.devices))
	for t := range b.devices {
		topics = append(topics, t)
	}
	return topics
}

// Run starts one worker per device and returns immediately.
func (b *Bridge) Run(ctx context.Context) {
	for _, d := range b.devices {
		go func() {
			for {
				select {
				case <-ctx.Done():
					return
				case c := <-d.queue:
					ok := b.execute(ctx, d, c)
					if b.done != nil {
						b.done(d.topic, ok)
					}
				}
			}
		}()
	}
}

// HandleMessage validates a command and queues it without blocking, so it may run on the MQTT client's router.
func (b *Bridge) HandleMessage(topic string, retained bool, payload []byte) {
	d, ok := b.devices[topic]
	if !ok {
		b.logger.Debug("ignore message on unknown topic", "topic", topic)
		return
	}
	if retained {
		// A retained set command would be replayed on every reconnect and erase gas counted since.
		b.logger.Warn("ignore retained command", "device", d.topic)
		return
	}
	v, err := ParseCommand(payload, b.maxReading)
	if err != nil {
		b.logger.Warn("ignore invalid command", "device", d.topic, "payload", truncate(string(payload), 64), "error", err)
		return
	}
	select {
	case d.queue <- command{value: v, received: time.Now()}:
	default:
		b.logger.Warn("drop command, device queue full", "device", d.topic, "requested", v.String())
	}
}

// execute sets the reading on one device. It answers on MQTT only when the read-back confirms the set.
func (b *Bridge) execute(ctx context.Context, d *device, c command) bool {
	v := c.value
	log := b.logger.With("device", d.topic, "address", d.address, "requested", v.String())
	before, err := b.loadSettings(ctx, d)
	if err != nil {
		log.Warn("read reading before set failed", "error", err)
		return false
	}
	if b.settings.Password != "" {
		if err := d.client.CheckPassword(ctx, b.settings.Password); err != nil {
			log.Warn("password check failed", "error", err)
			return false
		}
	}
	// The platform gives up long before this; a user may already have sent the value again, so a stale set is dropped.
	if age := time.Since(c.received); age > b.settings.MaxCommandAge {
		log.Warn("drop command, too old", "age", age.String(), "max_command_age", b.settings.MaxCommandAge.String(), "old", before.Reading)
		return false
	}
	if err := d.client.SetReading(ctx, v.String()); err != nil {
		log.Warn("set reading failed, outcome unknown", "old", before.Reading, "error", err)
		return false
	}
	if err := sleep(ctx, b.settings.SettleTime); err != nil {
		log.Warn("stopped before read-back, outcome unknown", "old", before.Reading)
		return false
	}
	after, err := b.loadSettings(ctx, d)
	if err != nil {
		log.Warn("read-back after set failed, outcome unknown", "old", before.Reading, "error", err)
		return false
	}
	if !applied(v, before.ReadingRat(), after.ReadingRat(), after.PulseVolume, b.tolerance) {
		log.Warn("read-back does not confirm the set", "old", before.Reading, "new", after.Reading)
		return false
	}
	log.Info("reading set", "old", before.Reading, "new", after.Reading)
	b.publishResult(d, before, after)
	return true
}

func (b *Bridge) loadSettings(ctx context.Context, d *device) (s gasguard.Settings, err error) {
	attempts := max(b.settings.GetAttempts, 1)
	for i := range attempts {
		if i > 0 {
			if err := sleep(ctx, b.settings.GetRetryDelay); err != nil {
				return s, err
			}
		}
		s, err = d.client.LoadSettings(ctx)
		if err == nil {
			return s, nil
		}
		b.logger.Debug("load_einstellungen failed", "device", d.topic, "attempt", i+1, "error", err)
	}
	return s, err
}

type response struct {
	GasStand struct {
		Alt json.Number `json:"Alt"`
		Neu json.Number `json:"Neu"`
	} `json:"GasStand"`
}

type correction struct {
	Art       string      `json:"Art"`
	StandAlt  json.Number `json:"StandAlt"`
	StandNeu  json.Number `json:"StandNeu"`
	TeilerAlt *int64      `json:"TeilerAlt,omitempty"`
	TeilerNeu *int64      `json:"TeilerNeu,omitempty"`
}

type live struct {
	Counter json.Number `json:"counter"`
}

func (b *Bridge) publishResult(d *device, before, after gasguard.Settings) {
	var resp response
	resp.GasStand.Alt = before.Reading
	resp.GasStand.Neu = after.Reading
	b.publish(d, d.topic+ResponseSuffix, resp)

	event := correction{Art: "Stand", StandAlt: before.Reading, StandNeu: after.Reading}
	oldDiv, okOld := divisor(before.PulseVolume)
	newDiv, okNew := divisor(after.PulseVolume)
	if okOld && okNew {
		event.TeilerAlt = &oldDiv
		event.TeilerNeu = &newDiv
	}
	b.publish(d, d.topic+EventSuffix, event)

	if b.settings.PublishLive {
		b.publish(d, d.topic+LiveSuffix, live{Counter: after.Reading})
	}
}

func (b *Bridge) publish(d *device, topic string, msg any) {
	payload, err := json.Marshal(msg)
	if err != nil {
		b.logger.Warn("encode message failed", "device", d.topic, "topic", topic, "error", err)
		return
	}
	if err := b.pub.Publish(topic, publishQos, false, payload); err != nil {
		b.logger.Warn("publish failed", "device", d.topic, "topic", topic, "error", err)
	}
}

func sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
