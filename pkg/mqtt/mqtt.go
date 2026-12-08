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

package mqtt

import (
	"fmt"
	"log/slog"
	"time"

	paho "github.com/eclipse/paho.mqtt.golang"
)

const (
	subscribeQos   = 2
	tokenTimeout   = 10 * time.Second
	connectTimeout = 30 * time.Second
)

type Handler func(topic string, retained bool, payload []byte)

type Client struct {
	client paho.Client
}

// New prepares a client that subscribes topics on every (re)connect. A failed subscription is sent to fatal,
// because the bridge would otherwise run deaf.
func New(broker, clientId, user, password string, topics []string, handler Handler, logger *slog.Logger, fatal chan<- error) *Client {
	filters := map[string]byte{}
	for _, t := range topics {
		filters[t] = subscribeQos
	}
	callback := func(_ paho.Client, m paho.Message) {
		payload := append([]byte(nil), m.Payload()...)
		handler(m.Topic(), m.Retained(), payload)
	}
	options := paho.NewClientOptions().
		AddBroker(broker).
		SetClientID(clientId).
		SetUsername(user).
		SetPassword(password).
		// A clean session never redelivers a command from an earlier connection, which would set the reading twice.
		SetCleanSession(true).
		SetAutoReconnect(true).
		SetConnectTimeout(connectTimeout).
		SetWriteTimeout(tokenTimeout).
		// The handler only queues, so it may run on the router and keep the arrival order.
		SetOrderMatters(true).
		SetConnectionLostHandler(func(_ paho.Client, err error) {
			logger.Warn("connection to mqtt broker lost", "error", err)
		}).
		SetOnConnectHandler(func(c paho.Client) {
			token := c.SubscribeMultiple(filters, callback)
			err := paho.WaitTokenTimeout(token, tokenTimeout)
			if err == nil {
				if st, ok := token.(*paho.SubscribeToken); ok {
					for topic, code := range st.Result() {
						if code == 0x80 {
							err = fmt.Errorf("broker refused subscription to %s", topic)
						}
					}
				}
			}
			if err != nil {
				select {
				case fatal <- fmt.Errorf("subscribe: %w", err):
				default:
				}
				return
			}
			logger.Info("connected to mqtt broker and subscribed", "topics", len(filters))
		})
	return &Client{client: paho.NewClient(options)}
}

func (c *Client) Connect() error {
	if err := paho.WaitTokenTimeout(c.client.Connect(), connectTimeout+tokenTimeout); err != nil {
		return fmt.Errorf("connect to mqtt broker: %w", err)
	}
	return nil
}

func (c *Client) Publish(topic string, qos byte, retained bool, payload []byte) error {
	return paho.WaitTokenTimeout(c.client.Publish(topic, qos, retained, payload), tokenTimeout)
}

func (c *Client) Disconnect() {
	c.client.Disconnect(250)
}
