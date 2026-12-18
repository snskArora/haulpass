#!/bin/sh
# A haulpass plugin in POSIX shell, to show how little a plugin needs: it says how many bytes a haul moved.
# It finds the call by matching text, which works because haulpass writes its messages without spaces.
# For anything real, use a language with a JSON parser. The protocol is described in plugin/README.md.
while IFS= read -r line; do
	case "$line" in
	*'"call":"hello"'*)
		printf '%s\n' '{"protocol":1,"name":"example-sh","supports":["after_haul"]}' ;;
	*'"call":"after_haul"'*)
		bytes=$(printf '%s' "$line" | sed -n 's/.*"bytes":\([0-9]*\).*/\1/p')
		printf '{"ok":true,"note":"%s bytes moved"}\n' "${bytes:-0}" ;;
	*)
		printf '%s\n' '{"ok":false,"error":"unknown call"}' ;;
	esac
done
