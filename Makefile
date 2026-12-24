.PHONY: check test test-short vet build-desktop build-android-core apk apk-release install clean

ANDROID_JNI_DIR := android/app/src/main/jniLibs/arm64-v8a
GRADLE := ./gradlew

vet:
	cd mcpd && go vet ./...

test:
	cd mcpd && go test -v -timeout 3m ./...

test-short:
	cd mcpd && go test -v -short -timeout 1m ./...

# Pre-build verification gate: runs vet + all containment, SSRF, auth, and MCP tests
check: vet test

build-desktop: check
	cd mcpd && go build -o ../build/mcpd ./cmd/mcpd

build-android-core: check
	mkdir -p $(ANDROID_JNI_DIR)
	cd mcpd && CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -ldflags="-s -w" -o ../$(ANDROID_JNI_DIR)/libmcpd.so ./cmd/mcpd
	ls -lh $(ANDROID_JNI_DIR)/libmcpd.so

apk: build-android-core
	cd android && ANDROID_HOME=$${ANDROID_HOME:-$$HOME/sdk} $(GRADLE) assembleDebug

apk-release: build-android-core
	cd android && ANDROID_HOME=$${ANDROID_HOME:-$$HOME/sdk} $(GRADLE) assembleRelease

install: apk
	adb install -r android/app/build/outputs/apk/debug/app-debug.apk

clean:
	rm -rf build $(ANDROID_JNI_DIR)/libmcpd.so android/app/build
