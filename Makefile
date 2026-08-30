# GT CORE — Part 1
# Go toolchain lazımdır (scripts/bootstrap-toolchain.sh offline mühit üçün)

GO ?= go
export GOFLAGS := -mod=vendor
export GOPROXY := off
export GOTOOLCHAIN := local

.PHONY: build test vet run bot loadtest clean

build:            ## server + bot binary-ləri
	$(GO) build -o bin/gameserver ./cmd/gameserver
	$(GO) build -o bin/udpbot ./cmd/udpbot

test:             ## bütün testlər (unit + E2E)
	$(GO) test ./... -count=1

vet:
	$(GO) vet ./...

run: build        ## dev rejimində işə sal (fayl store, yaddaş presence)
	DATA_DIR=./data ./bin/gameserver

run-full: build   ## tam rejim (PostgreSQL + Redis lazımdır)
	DATABASE_URL="postgres://gtuser:gt_pass_2026@127.0.0.1:5432/postgres" \
	REDIS_ADDR="127.0.0.1:6379" ./bin/gameserver

bot: build        ## 1 UDP bot
	./bin/udpbot -addr 127.0.0.1:8080 -name demo

loadtest: build   ## 150 bot ilə yükləmə testi
	./bin/udpbot -addr 127.0.0.1:8080 -n 150 -quiet -duration 60s

clean:
	rm -rf bin data
