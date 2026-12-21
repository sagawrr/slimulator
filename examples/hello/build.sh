#!/bin/sh
# Builds hello.apk with only SDK build-tools (aapt2, javac, d8, zipalign, apksigner).
set -e
cd "$(dirname "$0")"
: "${ANDROID_HOME:=$HOME/Library/Android/sdk}"
BT=$(ls -d "$ANDROID_HOME"/build-tools/* | sort -V | tail -1)
JAR=$(ls -d "$ANDROID_HOME"/platforms/android-* | sort -V | tail -1)/android.jar
OUT=$(mktemp -d)
"$BT/aapt2" link -o "$OUT/base.apk" --manifest AndroidManifest.xml -I "$JAR" --java "$OUT/gen"
javac -source 8 -target 8 -Xlint:-options -cp "$JAR" -d "$OUT/classes" MainActivity.java "$OUT/gen/com/example/hello/R.java"
"$BT/d8" --lib "$JAR" --output "$OUT" $(find "$OUT/classes" -name '*.class')
cp "$OUT/base.apk" "$OUT/u.apk" && (cd "$OUT" && zip -q u.apk classes.dex)
"$BT/zipalign" -f 4 "$OUT/u.apk" "$OUT/a.apk"
keytool -genkeypair -keystore "$OUT/k.ks" -storepass android -keypass android -alias k -keyalg RSA -keysize 2048 -validity 10000 -dname CN=slimulator >/dev/null 2>&1
"$BT/apksigner" sign --ks "$OUT/k.ks" --ks-pass pass:android --out hello.apk "$OUT/a.apk"
echo "built $(pwd)/hello.apk"
