# Flightrec playground

Open [index.html](index.html) from a local checkout in a browser. No server, account, log upload or external scripts are required. On GitHub, download the raw HTML file before opening it.

The first panel simulates the order in which a checkout writes records. The second estimates log volume for a separate stream of traffic. Change the failure rate from 1% to 100% to see when line savings disappear. The estimates assume fixed-size lines. Actual JSON field sizes, compression, ingestion pricing and failure rates vary.

Verify the behavior with Go 1.26 or later.

```sh
go run github.com/haawklabs/flightrec/examples/demo@v0.12.0
```

The demo processes 1,000 requests and checks that an error and 20 ordered debug steps survive for a failed trace. It measures bytes directly.
