APP_ID := com.example.app

.PHONY: build test pack clean

build:
	mkdir -p bin
	CGO_ENABLED=0 go build -trimpath -o bin/server ./server

test:
	CGO_ENABLED=0 go test ./...

pack: build
	mkdir -p dist
	./scripts/pack-app.sh . dist/$(APP_ID).opkg

clean:
	rm -rf bin dist
