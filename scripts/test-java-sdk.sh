#!/bin/sh
# Runs the Java SDK tests without Maven: only a JDK (11 or later) is needed.
#   sh scripts/test-java-sdk.sh
# The jars sdks/java/pom.xml declares (Jackson, and JUnit's console launcher) are downloaded once
# from Maven Central into ~/.cache/paymesh-sdk-deps/java and checked against Maven Central's SHA-1.
# With Maven installed, `cd sdks/java && mvn verify` does the same.
set -eu
cd "$(dirname "$0")/.." || exit 1

jackson=$(sed -n 's:.*<jackson.version>\(.*\)</jackson.version>.*:\1:p' sdks/java/pom.xml)
junit=$(sed -n 's:.*<junit.version>\(.*\)</junit.version>.*:\1:p' sdks/java/pom.xml)
# JUnit Jupiter 5.x ships with the JUnit Platform 1.x of the same minor version.
platform="1.${junit#5.}"
deps="${PAYMESH_SDK_DEPS:-$HOME/.cache/paymesh-sdk-deps}/java"
mkdir -p "$deps"

fetch() { # group/path artifact version
  jar="$2-$3.jar"
  if [ -f "$deps/$jar" ]; then return; fi
  url="https://repo1.maven.org/maven2/$1/$2/$3/$jar"
  curl -fsSL -o "$deps/$jar.part" "$url"
  want=$(curl -fsSL "$url.sha1" | cut -c1-40)
  got=$(shasum -a 1 "$deps/$jar.part" | cut -d' ' -f1)
  if [ "$want" != "$got" ]; then
    rm -f "$deps/$jar.part"
    echo "checksum mismatch for $jar" >&2
    exit 1
  fi
  mv "$deps/$jar.part" "$deps/$jar"
}
fetch com/fasterxml/jackson/core jackson-databind "$jackson"
fetch com/fasterxml/jackson/core jackson-core "$jackson"
fetch com/fasterxml/jackson/core jackson-annotations "$jackson"
fetch org/junit/platform junit-platform-console-standalone "$platform"

if [ -n "${JAVA_HOME:-}" ]; then bin="$JAVA_HOME/bin/"; else bin=""; fi
out=$(mktemp -d)
trap 'rm -rf "$out"' EXIT
cp="$deps/jackson-databind-$jackson.jar:$deps/jackson-core-$jackson.jar:$deps/jackson-annotations-$jackson.jar"
launcher="$deps/junit-platform-console-standalone-$platform.jar"

cd sdks/java
find src/main -name '*.java' > "$out/main.txt"
find src/test -name '*.java' > "$out/test.txt"
"${bin}javac" --release 11 -Xlint:all -Werror -d "$out/main" -cp "$cp" @"$out/main.txt"
"${bin}javac" --release 11 -d "$out/test" -cp "$cp:$out/main:$launcher" @"$out/test.txt"
"${bin}java" -jar "$launcher" execute -cp "$cp:$out/main:$out/test" --scan-classpath --details=summary --disable-banner --fail-if-no-tests
