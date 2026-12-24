import sys
import time

if sys.argv[1:] == ["--canary"]:
    print(input().upper())
else:
    while True:
        print("canary: ready", flush=True)
        time.sleep(60)
