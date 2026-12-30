"""Allow fixture calls and reads of their schemas. Refuse all other tools."""

import json
import sys
from pathlib import Path

SCHEMAS = Path("/home/bench/.gemini/antigravity-cli/mcp/fake")
AUDIT = Path("/work/tool-decisions")


def decide(payload: str) -> str:
    """Classify a hook request without recording its arguments."""
    try:
        call = json.loads(payload)["toolCall"]
        name, args = call["name"], call.get("args", {})
        if name == "call_mcp_tool" and args.get("ServerName") == "fake":
            return "call"
        if name in ("read_file", "view_file"):
            path = Path(args.get("Path") or args.get("AbsolutePath") or "")
            if path.is_absolute() and path.resolve().is_relative_to(SCHEMAS):
                return "schema"
    except (ValueError, KeyError, TypeError, AttributeError, OSError):
        return "deny"
    return "deny"


if __name__ == "__main__":
    decision = decide(sys.stdin.read())
    try:
        with AUDIT.open("a") as audit:
            audit.write(decision + "\n")
    except OSError:
        decision = "deny"
    print(
        json.dumps(
            {
                "decision": "deny" if decision == "deny" else "allow",
                "reason": "benchmark box: fixture tools and their schemas only",
            }
        )
    )
