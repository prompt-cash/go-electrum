package electrum

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"maps"
	"slices"
	"sync"
)

// SubscribeHeadersResp represent the response to SubscribeHeaders().
type SubscribeHeadersResp struct {
	Result *SubscribeHeadersResult `json:"result"`
}

// SubscribeHeadersNotif represent the notification to SubscribeHeaders().
type SubscribeHeadersNotif struct {
	Params []*SubscribeHeadersResult `json:"params"`
}

// SubscribeHeadersResult represents the content of the result field in the response to SubscribeHeaders().
type SubscribeHeadersResult struct {
	Height int32  `json:"height,omitempty"`
	Hex    string `json:"hex"`
}

// decodePush decodes a notification. A malformed one is skipped, it must not end the subscription.
func decodePush(content []byte, v interface{}) bool {
	if err := json.Unmarshal(content, v); err != nil {
		if DebugMode {
			log.Printf("Unmarshal notification failed: %v", err)
		}
		return false
	}
	return true
}

// SubscribeHeaders subscribes to receive block headers notifications when new blocks are found.
// The first value is the current chain tip. The channel is closed when the client shuts down or
// loses its connection.
// https://electrumx.readthedocs.io/en/latest/protocol-methods.html#blockchain-headers-subscribe
func (s *Client) SubscribeHeaders(ctx context.Context) (<-chan *SubscribeHeadersResult, error) {
	const method = "blockchain.headers.subscribe"
	var q *queue[*SubscribeHeadersResult]

	_, err := s.call(ctx, method, []interface{}{}, func(content []byte) error {
		var resp SubscribeHeadersResp
		if err := json.Unmarshal(content, &resp); err != nil {
			return err
		}

		q = newQueue[*SubscribeHeadersResult](s.quit)
		if resp.Result != nil {
			q.push(resp.Result)
		}
		s.handlePush(method, func(content []byte) {
			var notif SubscribeHeadersNotif
			if !decodePush(content, &notif) {
				return
			}
			for _, param := range notif.Params {
				if param != nil {
					q.push(param)
				}
			}
		})
		return nil
	})
	if err != nil {
		return nil, err
	}

	return q.out, nil
}

// ScripthashSubscription receives the status changes of any number of scripthashes on one
// channel. It is safe for concurrent use.
type ScripthashSubscription struct {
	server *Client
	notifs *queue[*SubscribeNotif]

	lock          sync.RWMutex
	subscribedSH  map[string]struct{}
	scripthashMap map[string]string // scripthash -> address
}

// SubscribeNotif represent the notification to SubscribeScripthash() and SubscribeMasternode().
type SubscribeNotif struct {
	Params [2]string `json:"params"`
}

// SubscribeScripthash returns an empty subscription, to be filled with Add(), and its channel.
//
// No notification is dropped while connected: those the caller has not read yet are kept in memory.
// The channel is closed when the client shuts down or loses its connection, discarding unread
// notifications. After reconnecting, Add() reports the current status of each scripthash.
func (s *Client) SubscribeScripthash() (*ScripthashSubscription, <-chan *SubscribeNotif) {
	sub := &ScripthashSubscription{
		server:        s,
		notifs:        newQueue[*SubscribeNotif](s.quit),
		subscribedSH:  make(map[string]struct{}),
		scripthashMap: make(map[string]string),
	}

	s.handlePush("blockchain.scripthash.subscribe", func(content []byte) {
		var notif SubscribeNotif
		if !decodePush(content, &notif) {
			return
		}

		sub.lock.RLock()
		_, ok := sub.subscribedSH[notif.Params[0]]
		sub.lock.RUnlock()
		if ok {
			sub.notifs.push(&notif)
		}
	})

	return sub, sub.notifs.out
}

// Add subscribes to a scripthash. If it has any history, its current status is sent to the
// channel first. The optional address can be looked up with GetAddress().
func (sub *ScripthashSubscription) Add(ctx context.Context, scripthash string, address ...string) error {
	return sub.subscribe(ctx, scripthash, func() bool {
		sub.subscribedSH[scripthash] = struct{}{}
		if len(address) > 0 {
			sub.scripthashMap[scripthash] = address[0]
		}
		return true
	})
}

// subscribe sends the subscription request. On success it calls accept with sub.lock held, and
// passes the current status to the subscriber if accept returns true. Doing this in the reply
// handler means that no notification following the reply can be missed or overtake it.
func (sub *ScripthashSubscription) subscribe(ctx context.Context, scripthash string, accept func() bool) error {
	_, err := sub.server.call(ctx, "blockchain.scripthash.subscribe", []interface{}{scripthash}, func(content []byte) error {
		var resp basicResp
		if err := json.Unmarshal(content, &resp); err != nil {
			return err
		}

		sub.lock.Lock()
		accepted := accept()
		sub.lock.Unlock()
		if accepted && len(resp.Result) > 0 {
			sub.notifs.push(&SubscribeNotif{[2]string{scripthash, resp.Result}})
		}
		return nil
	})
	return err
}

// GetAddress ...
func (sub *ScripthashSubscription) GetAddress(scripthash string) (string, error) {
	sub.lock.RLock()
	defer sub.lock.RUnlock()

	address, ok := sub.scripthashMap[scripthash]
	if ok {
		return address, nil
	}

	return "", errors.New("scripthash not found in map")
}

// GetScripthash ...
func (sub *ScripthashSubscription) GetScripthash(address string) (string, error) {
	sub.lock.RLock()
	defer sub.lock.RUnlock()

	return sub.findScripthash(address)
}

// findScripthash requires sub.lock to be held.
func (sub *ScripthashSubscription) findScripthash(address string) (string, error) {
	for k, v := range sub.scripthashMap {
		if v == address {
			return k, nil
		}
	}

	return "", errors.New("address not found in map")
}

// GetChannel ...
func (sub *ScripthashSubscription) GetChannel() <-chan *SubscribeNotif {
	return sub.notifs.out
}

// Remove stops notifications for a scripthash. Those already waiting to be read are still delivered.
func (sub *ScripthashSubscription) Remove(scripthash string) error {
	sub.lock.Lock()
	defer sub.lock.Unlock()

	return sub.remove(scripthash)
}

// remove requires sub.lock to be held.
func (sub *ScripthashSubscription) remove(scripthash string) error {
	if _, ok := sub.subscribedSH[scripthash]; !ok {
		return errors.New("scripthash not found")
	}
	delete(sub.subscribedSH, scripthash)
	return nil
}

// RemoveAddress does the same as Remove() for an address passed to Add(), and forgets the address.
func (sub *ScripthashSubscription) RemoveAddress(address string) error {
	sub.lock.Lock()
	defer sub.lock.Unlock()

	scripthash, err := sub.findScripthash(address)
	if err != nil {
		return err
	}
	if err := sub.remove(scripthash); err != nil {
		return err
	}
	delete(sub.scripthashMap, scripthash)
	return nil
}

// Resubscribe subscribes to all scripthashes again on the same connection, which reports the
// current status of each. After a disconnect, create a new client and subscription instead.
func (sub *ScripthashSubscription) Resubscribe(ctx context.Context) error {
	sub.lock.RLock()
	scripthashes := slices.Collect(maps.Keys(sub.subscribedSH))
	sub.lock.RUnlock()

	for _, scripthash := range scripthashes {
		err := sub.subscribe(ctx, scripthash, func() bool {
			_, ok := sub.subscribedSH[scripthash] // may have been removed in the meantime
			return ok
		})
		if err != nil {
			return err
		}
	}

	return nil
}

// SubscribeMasternode subscribes to receive notifications when a masternode status changes.
// The channel is closed when the client shuts down or loses its connection.
// https://electrumx.readthedocs.io/en/latest/protocol-methods.html#blockchain-headers-subscribe
func (s *Client) SubscribeMasternode(ctx context.Context, collateral string) (<-chan string, error) {
	const method = "blockchain.masternode.subscribe"
	var q *queue[string]

	_, err := s.call(ctx, method, []interface{}{collateral}, func(content []byte) error {
		var resp basicResp
		if err := json.Unmarshal(content, &resp); err != nil {
			return err
		}

		q = newQueue[string](s.quit)
		if len(resp.Result) > 0 {
			q.push(resp.Result)
		}
		s.handlePush(method, func(content []byte) {
			var notif SubscribeNotif
			if !decodePush(content, &notif) {
				return
			}
			for _, param := range notif.Params {
				q.push(param)
			}
		})
		return nil
	})
	if err != nil {
		return nil, err
	}

	return q.out, nil
}
