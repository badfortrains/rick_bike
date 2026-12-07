.PHONY: build test scrape enrich run stats

build:
	go build -o bin/rick_bike ./cmd/rick_bike

test:
	go test -v ./...

scrape: build
	./bin/rick_bike scrape

enrich: build
	./bin/rick_bike enrich

run: build
	./bin/rick_bike run

stats: build
	./bin/rick_bike stats

