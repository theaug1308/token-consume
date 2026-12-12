"""Send exactly one small real Responses request using local configuration."""
import argparse
import json

from engine import ProviderError, call_provider, load_settings, normalize_config, scrub


def main():
    parser = argparse.ArgumentParser(description="One-request gateway compatibility probe")
    parser.add_argument("--input-tokens", type=int, default=0, help="0 sends a tiny prompt; larger values test synthetic context")
    parser.add_argument("--output-tokens", type=int, default=16)
    parser.add_argument("--timeout", type=int, default=30)
    parser.add_argument("--stream", action=argparse.BooleanOptionalAction, default=True,
                        help="stream SSE (default on: stable path on this gateway; --no-stream for plain JSON)")
    args = parser.parse_args()
    config = normalize_config({"stop_on_target": False, "stream": args.stream, "output_tokens": args.output_tokens, "request_timeout": args.timeout, "input_tokens": max(256, args.input_tokens)}, load_settings())
    text = "Reply with READY."
    if args.input_tokens:
        from engine import make_input
        text = make_input(config)
    try:
        usage, text, response_id, status = call_provider(config, text)
        result = {"ok": True, "status": status, "stream": config["stream"], "response_id": response_id, "usage": usage, "text": scrub(text[:500], config["api_key"])}
        code = 0
    except ProviderError as exc:
        result = {"ok": False, "status": exc.status, "stream": config["stream"], "error": scrub(exc, config["api_key"]), "error_code": exc.code or None, "usage": exc.usage}
        code = 1
    print(json.dumps(result, ensure_ascii=True, indent=2))
    return code


if __name__ == "__main__":
    raise SystemExit(main())
