module github.com/jerrinot/ap-query

go 1.25.0

toolchain go1.27.1

require (
	github.com/google/pprof v0.0.0-20260507013755-92041b743c96
	github.com/grafana/jfr-parser v0.19.0
	github.com/spf13/cobra v1.10.2
	go.starlark.net v0.0.0-20260210143700-b62fd896b91b
)

require (
	github.com/inconshreveable/mousetrap v1.1.0 // indirect
	github.com/spf13/pflag v1.0.9 // indirect
	golang.org/x/sys v0.32.0 // indirect
	golang.org/x/text v0.39.0 // indirect
)

replace github.com/grafana/jfr-parser => github.com/jerrinot/pyroscope-jfr-parser v0.19.1-0.20261226203334-5da8067d6a54
