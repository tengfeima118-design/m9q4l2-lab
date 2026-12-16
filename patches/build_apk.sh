#!/bin/bash
# AgentHub v6 APK 构建（基座 = workbuddy2api-panel；无 Gradle 手编链路）
#   aapt2 compile → link → javac → d8 → zip .so → zipalign -P 16 → apksigner(v1+v2)
set -euo pipefail
V4="$(cd "$(dirname "$0")/.." && pwd)"
OUT="$V4/out"
BG="$V4/buildgen"

SDK="${ANDROID_HOME:-${ANDROID_SDK_ROOT:-}}"
[ -n "$SDK" ] || { echo "::error::ANDROID_HOME 未设置"; exit 1; }
BT="$SDK/build-tools/$(ls -1 "$SDK/build-tools" 2>/dev/null | sort -V | tail -1)"
[ -d "$BT" ] || { echo "::error::build-tools 不存在"; exit 1; }
AJ=""
for d in "$SDK"/platforms/android-*/; do [ -f "$d/android.jar" ] && AJ="$d/android.jar" && break; done
[ -n "$AJ" ] || { echo "::error::android.jar 不存在"; exit 1; }
for t in aapt2 d8 zipalign apksigner; do [ -x "$BT/$t" ] || { echo "::error::缺 $t"; exit 1; }; done

echo "SDK=$SDK" "BT=$BT" "AJ=$AJ"
rm -rf "$OUT" "$BG"
mkdir -p "$OUT/jni/lib/arm64-v8a" "$BG/gen" "$BG/classes" "$BG/dex"

# 1. 编 Go 网关 → libhub.so
( cd "$V4" && CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "-s -w" -o "$OUT/jni/lib/arm64-v8a/libhub.so" ./cmd/server )
ls -lh "$OUT/jni/lib/arm64-v8a/libhub.so"

# 2. 壳源码
SRC="$V4/build/apk-src"
rm -rf "$SRC"; mkdir -p "$V4/build"
cp -r "$V4/shell-src" "$SRC"

# 3. 资源编译 + 链接
"$BT/aapt2" compile --dir "$SRC/res" -o "$BG/res.zip"
"$BT/aapt2" link -o "$BG/base.apk" -I "$AJ" \
  --manifest "$SRC/AndroidManifest.xml" -R "$BG/res.zip" \
  --java "$BG/gen" --min-sdk-version 24 --target-sdk-version 34 \
  --version-code 6 --version-name 6.0.0 --auto-add-overlay

# 4. javac 全部 java（含 R.java）
find "$SRC/java" "$BG/gen" -name '*.java' > "$BG/sources.txt"
cat "$BG/sources.txt"
javac --release 11 -encoding UTF-8 -nowarn -classpath "$AJ" -d "$BG/classes" @"$BG/sources.txt"
echo "class count: $(find "$BG/classes" -name '*.class' | wc -l)"

# 5. d8
find "$BG/classes" -name '*.class' > "$BG/classes.txt"
"$BT/d8" --release --min-api 24 --lib "$AJ" --output "$BG/dex" @"$BG/classes.txt"
ls -l "$BG/dex"

# 6. 组装
cp "$BG/base.apk" "$BG/unsigned.apk"
( cd "$BG/dex" && zip -q -X "$BG/unsigned.apk" classes.dex )
( cd "$OUT/jni" && zip -q -X -0 "$BG/unsigned.apk" lib/arm64-v8a/libhub.so )

# 7. 对齐 + 签名
"$BT/zipalign" -P 16 -f 4 "$BG/unsigned.apk" "$BG/aligned.apk"
KS="$RUNNER_TEMP/ah4.ks"; KP="ah4pass123"
if [ ! -f "$KS" ]; then
  keytool -genkeypair -keystore "$KS" -alias ah4 -keyalg RSA -keysize 2048 -validity 10000 \
    -storepass "$KP" -keypass "$KP" -dname "CN=AH4, OU=Self, O=AH4, L=NA, ST=NA, C=CN" >/dev/null 2>&1
fi
printf '%s\n' "$KP" > "$RUNNER_TEMP/ks4.pass"
APK="$OUT/AgentHub-v6.apk"
"$BT/apksigner" sign --ks "$KS" --ks-pass "file:$RUNNER_TEMP/ks4.pass" \
  --ks-key-alias ah4 --min-sdk-version 24 \
  --v1-signing-enabled true --v2-signing-enabled true \
  --v3-signing-enabled false --v4-signing-enabled false \
  --out "$APK" "$BG/aligned.apk"
"$BT/apksigner" verify --verbose "$APK"
python3 - "$APK" <<'PY'
import sys, zipfile
z = zipfile.ZipFile(sys.argv[1]); n = set(z.namelist())
assert 'classes.dex' in n and 'lib/arm64-v8a/libhub.so' in n
assert any(x.startswith('META-INF/') and x.endswith(('.SF', '.RSA')) for x in n), 'v1 sig missing'
print('APK OK entries', len(n))
PY
ls -lh "$APK"
echo "APK_BUILT=$APK"
