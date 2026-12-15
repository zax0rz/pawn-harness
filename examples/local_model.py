"""Single-user local inference example. Only accepts a cached base and local PEFT adapter."""
import argparse
import json
import time
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path

import torch
from peft import PeftModel
from transformers import AutoModelForCausalLM, AutoTokenizer


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--adapter", required=True, type=Path)
    parser.add_argument("--model-id", required=True)
    parser.add_argument("--base", default="Qwen/Qwen2.5-1.5B-Instruct")
    parser.add_argument("--revision", default="989aa7980e4cf806f80c7fef2b1adb7bc71aa306")
    parser.add_argument("--port", type=int, default=0)
    args = parser.parse_args()
    adapter = args.adapter.resolve(strict=True)
    if not (adapter / "adapter_model.safetensors").is_file():
        parser.error("expected a local adapter_model.safetensors")
    torch.set_num_threads(5)
    device = "cuda" if torch.cuda.is_available() else "cpu"
    opts = dict(revision=args.revision, local_files_only=True)
    tokenizer = AutoTokenizer.from_pretrained(args.base, **opts)
    base = AutoModelForCausalLM.from_pretrained(
        args.base, dtype=torch.float16 if device == "cuda" else torch.float32,
        use_safetensors=True, **opts
    )
    model = PeftModel.from_pretrained(base, str(adapter), local_files_only=True)
    model = model.merge_and_unload().to(device).eval()

    class Handler(BaseHTTPRequestHandler):
        def do_POST(self):
            if self.path != "/v1/chat/completions":
                return self.send_error(404)
            self.connection.settimeout(10)
            try:
                size = int(self.headers.get("Content-Length", "0"))
                if not 0 < size <= 32768:
                    return self.send_error(413)
                req = json.loads(self.rfile.read(size))
                if not isinstance(req, dict) or req.get("model") != args.model_id:
                    return self.send_error(400)
                cap = req["max_tokens"]
                messages = req["messages"]
                if (type(cap) is not int or not 1 <= cap <= 352 or req.get("stream")
                        or req.get("temperature") != 0 or not isinstance(messages, list)
                        or [m["role"] for m in messages] != ["system", "user"]
                        or not all(isinstance(m["content"], str) for m in messages)):
                    return self.send_error(400)
                text = tokenizer.apply_chat_template(
                    messages, tokenize=False, add_generation_prompt=True
                )
                inputs = tokenizer(text, return_tensors="pt", add_special_tokens=False)
            except (KeyError, TypeError, ValueError, UnicodeError):
                return self.send_error(400)
            n = inputs.input_ids.shape[1]
            if n > 2048:
                return self.send_error(413)
            start = time.monotonic()
            with torch.inference_mode():
                tokens = model.generate(
                    **inputs.to(device), do_sample=False, max_new_tokens=cap,
                    pad_token_id=tokenizer.pad_token_id, eos_token_id=tokenizer.eos_token_id
                )[0, n:]
            raw = tokenizer.decode(tokens, skip_special_tokens=True)
            stopped = tokens[-1].item() == tokenizer.eos_token_id
            print(json.dumps(dict(prompt_tokens=n, generated_tokens=len(tokens),
                                  seconds=round(time.monotonic()-start, 3))), flush=True)
            response = json.dumps({
                "model": args.model_id,
                "choices": [{"index": 0, "message": {"role": "assistant", "content": raw},
                             "finish_reason": "stop" if stopped else "length"}],
            }).encode()
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(response)))
            self.end_headers()
            self.wfile.write(response)

    with HTTPServer(("127.0.0.1", args.port), Handler) as server:
        print(f"http://127.0.0.1:{server.server_port}/v1/chat/completions", flush=True)
        server.serve_forever()


if __name__ == "__main__":
    main()
