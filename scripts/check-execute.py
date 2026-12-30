"""Check the demo execute reply for the known result."""

import json
import sys


def main():
    language = sys.argv[1]
    reply = json.load(sys.stdin)
    if reply.get("result") != 2 or reply.get("ok") is not True:
        sys.exit(
            f"{language} execute did not return ok with result 2, got {json.dumps(reply)[:500]}"
        )
    print(f"{language} execute returned ok with result 2")


if __name__ == "__main__":
    main()
