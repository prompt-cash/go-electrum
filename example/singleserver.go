package main

import (
	"context"
	"log"
	"time"

	"github.com/prompt-cash/go-electrum/electrum"
)

const (
	server  = "bch.imaginary.cash:50002"
	address = "bitcoincash:qpm2qsznhks23z7629mms6s4cwef74vcwvy22gdx6a"

	requestTimeout = 30 * time.Second
)

// Watches an address until the connection is lost.
func main() {
	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()

	client, err := electrum.NewClientSSL(ctx, server, nil)
	if err != nil {
		log.Fatal(err)
	}
	defer client.Shutdown()
	log.Printf("Connected to %s [Protocol %s]", client.ServerSoftwareVersion(), client.NegotiatedProtocolVersion())

	scripthash, err := electrum.AddressToElectrumScriptHash(address)
	if err != nil {
		log.Fatal(err)
	}
	sub, notifs := client.SubscribeScripthash()
	if err := sub.Add(ctx, scripthash, address); err != nil {
		log.Fatal(err)
	}

	// Servers drop idle connections, so send a ping every minute.
	ping := time.NewTicker(time.Minute)
	defer ping.Stop()

	for {
		select {
		case notif, ok := <-notifs:
			if !ok {
				// Real programs should connect and subscribe again here.
				log.Printf("Connection lost: %v", <-client.Error)
				return
			}
			log.Printf("New status of %s: %s", address, notif.Params[1])
		case <-ping.C:
			pingCtx, cancel := context.WithTimeout(context.Background(), requestTimeout)
			if err := client.Ping(pingCtx); err != nil {
				log.Printf("Ping failed: %v", err)
				client.Shutdown()
				cancel()
				return
			}
			cancel()
		}
	}
}
