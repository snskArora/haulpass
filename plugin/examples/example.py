#!/usr/bin/env python3
"""A haulpass plugin in Python, with nothing but the standard library.

It counts the files of each haul and, when its settings hold no "greeting", asks the user for one.
Name its absolute path in a profile's "plugins" list. The protocol is described in plugin/README.md.
"""
import json
import sys

greeting = None


def send(message):
    sys.stdout.write(json.dumps(message) + "\n")
    sys.stdout.flush()


def receive():
    line = sys.stdin.readline()
    if not line:
        sys.exit(0)  # haulpass closed our input: time to go
    return json.loads(line)


while True:
    message = receive()
    call = message.get("call")
    if call == "hello":
        if 1 not in message.get("protocols", []):
            send({"ok": False, "error": "this plugin speaks protocol 1"})
            continue
        send({"protocol": 1, "name": "example", "supports": ["configure", "after_haul"]})
    elif call == "configure":
        greeting = message.get("settings", {}).get("greeting")
        if not greeting:
            send({"ask": "Greeting for the example plugin", "secret": False})
            reply = receive()
            if "answer" not in reply:
                send({"ok": False, "error": "no greeting: " + reply.get("error", "no answer")})
                continue
            greeting = reply["answer"]
        send({"ok": True})
    elif call == "after_haul":
        report = message["report"]
        print("this line is for the haulpass log", file=sys.stderr)
        send({"ok": True, "note": "%s, %d files reached %s" % (greeting, len(report["stamped"]), report["dest"])})
    else:
        send({"ok": False, "error": "unknown call %r" % call})
