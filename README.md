# go-electrum [![GoDoc](https://pkg.go.dev/badge/github.com/prompt-cash/go-electrum/electrum.svg)](https://pkg.go.dev/github.com/prompt-cash/go-electrum/electrum)
A pure Go [Electrum Cash](https://electrum-cash-protocol.readthedocs.io/) client library for Bitcoin Cash, including CashTokens (protocol 1.5).
This makes it easy to write cryptocurrencies based services in a trustless fashion using Go without having to run a full node.

![go-electrum](media/logo.png)

## Usage
```bash
$ go get github.com/prompt-cash/go-electrum
```

```go
package main

import (
	"context"
	"log"
	"time"

	"github.com/prompt-cash/go-electrum/electrum"
)

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// Connects over TLS and negotiates the protocol version. Use NewClientTCP for plain TCP.
	client, err := electrum.NewClientSSL(ctx, "bch.imaginary.cash:50002", nil)
	if err != nil {
		log.Fatal(err)
	}
	defer client.Shutdown()

	// The protocol identifies an address by its script hash. Legacy and CashAddr addresses are accepted.
	scripthash, err := electrum.AddressToElectrumScriptHash("bitcoincash:qpm2qsznhks23z7629mms6s4cwef74vcwvy22gdx6a")
	if err != nil {
		log.Fatal(err)
	}
	balance, err := client.GetBalance(ctx, scripthash)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("Confirmed balance:   %.0f satoshis", balance.Confirmed)
	log.Printf("Unconfirmed balance: %.0f satoshis", balance.Unconfirmed)
}
```

See [example/](example) for a program that watches an address and keeps the connection alive.

### Subscriptions
- Notifications are queued without a limit, so a slow reader does not miss any while connected.
- Subscription channels are **closed** when the connection is lost or `Shutdown()` is called. Read them with
  `for notif := range ch` or `notif, ok := <-ch`. `client.Error` holds the reason for a lost connection.
- There is no automatic reconnect. Create a new client and subscribe again; `Add()` then reports the current
  status of each script hash.

### Errors
An error reported by the server is an `*electrum.RPCError` with its code and message:

```go
var rpcErr *electrum.RPCError
if errors.As(err, &rpcErr) {
	log.Printf("server error %d: %s", rpcErr.Code, rpcErr.Message)
}
```

# License
go-electrum is licensed under the MIT license. See LICENSE file for more details.

Copyright (c) 2022 Roman Maklakov  
Copyright (c) 2019 Ian Descôteaux  
Copyright (c) 2015 Tristan Rice

Based on Tristan Rice [go-electrum](https://github.com/d4l3k/go-electrum) unmaintained library.
