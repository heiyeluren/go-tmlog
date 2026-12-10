.PHONY: test race vet fuzz bench compare cover loadtest

test: vet race

vet:
	gofmt -l . | (! grep .) || (echo "gofmt needed"; exit 1)
	go vet ./...

race:
	go test -race -count=1 ./...

fuzz:
	go test -run=^$$ -fuzz=FuzzEncoders -fuzztime=30s .

bench:
	go test -run=^$$ -bench=. -benchmem -count=6 . ./trace

compare:
	cd benchmarks && go test -run=^$$ -bench=. -benchmem -count=6 .

cover:
	go test -coverprofile=cover.out ./... && go tool cover -func=cover.out | tail -1

# 持续压测：QPS / MB/s / 延迟分位数 + 读回校验（详见 benchmarks/cmd/loadtest）
loadtest:
	cd benchmarks && go run ./cmd/loadtest -lib tmlog -g 64 -d 5s -rotate-mb 64 -verify
