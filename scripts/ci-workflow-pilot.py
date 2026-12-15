#!/usr/bin/env python3
"""Trigger one workflow twice and wait for its single successful outcome."""

import argparse
import json
import os
import re
import sys
import time
from urllib.error import HTTPError
from urllib.parse import quote, urlsplit
from urllib.request import HTTPRedirectHandler, Request, build_opener


class NoRedirect(HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


def run(args, credential):
    base = urlsplit(args.url)
    if (base.scheme not in ("http", "https") or not base.hostname or base.username is not None
            or base.path not in ("", "/") or base.query or base.fragment):
        raise ValueError("provide the server origin without a path, query, or credentials")
    if base.scheme == "http" and base.hostname not in ("localhost", "127.0.0.1", "::1"):
        raise ValueError("use HTTPS for a non-local server")
    if args.timeout <= 0:
        raise ValueError("timeout must be positive")
    if not args.delivery or len(args.delivery) > 128 or args.delivery.strip() != args.delivery:
        raise ValueError("delivery ID must contain 1–128 characters without surrounding whitespace")
    if args.workflow == args.other_workflow:
        raise ValueError("the denial check must use a different workflow")
    origin = args.url.rstrip("/")
    opener = build_opener(NoRedirect())
    deadline = time.monotonic() + args.timeout

    def request(method, path, expect, delivery=None):
        remaining = deadline - time.monotonic()
        if remaining <= 0:
            raise TimeoutError("workflow pilot exceeded its deadline")
        headers = {"Authorization": "Bearer " + credential}
        if delivery:
            headers["Idempotency-Key"] = delivery
        req = Request(origin + path, headers=headers, method=method)
        try:
            response = opener.open(req, timeout=min(remaining, 5))
        except HTTPError as err:
            response = err
        with response:
            if response.code != expect:
                raise RuntimeError(f"{method} {path} returned HTTP {response.code}, expected {expect}")
            if expect >= 400:
                return None, None
            body = response.read(65537)
            if len(body) > 65536:
                raise RuntimeError("the server response exceeded 64 KiB")
            data = json.loads(body)
            if not isinstance(data, dict):
                raise RuntimeError("the server response was not a JSON object")
            return data, response.headers.get("Location")

    def start_path(workflow):
        return "/api/v1/workflows/" + quote(workflow, safe="") + "/execute"

    request("POST", start_path(args.other_workflow), 403, args.delivery)
    path = start_path(args.workflow)
    started, location = request("POST", path, 202, args.delivery)
    run_id = started.get("runId", "")
    if not isinstance(run_id, str) or not re.fullmatch(r"[A-Za-z0-9-]+", run_id):
        raise RuntimeError("the server returned an invalid run ID")
    detail = "/api/v1/executions/" + run_id
    if started.get("workflowId") != args.workflow or location != detail + "/status":
        raise RuntimeError("the server returned the wrong workflow or status location")
    duplicate, repeat_location = request("POST", path, 202, args.delivery)
    if duplicate.get("runId") != run_id or repeat_location != location:
        raise RuntimeError("duplicate delivery did not return the same run")
    request("GET", detail, 403)

    while True:
        status, _ = request("GET", location, 200)
        if (set(status) != {"runId", "workflowId", "status"} or
                status["runId"] != run_id or status["workflowId"] != args.workflow):
            raise RuntimeError("the status response exposed extra fields or identified another run")
        if status["status"] == "COMPLETED":
            print(f"workflow {args.workflow} completed as {run_id}")
            return
        if status["status"] not in ("QUEUED", "RUNNING"):
            raise RuntimeError(f"workflow finished with status {status['status']}")
        time.sleep(max(0, min(1, deadline - time.monotonic())))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--url", required=True)
    parser.add_argument("--workflow", required=True)
    parser.add_argument("--other-workflow", required=True)
    parser.add_argument("--delivery", required=True, help="stable ID of the logical CI run")
    parser.add_argument("--timeout", type=int, default=60)
    args = parser.parse_args()
    token = os.getenv("WORKFLOW_TRIGGER_KEY")
    if not token:
        parser.error("WORKFLOW_TRIGGER_KEY is required")
    try:
        run(args, token)
    except (OSError, ValueError, RuntimeError) as err:
        print(f"workflow pilot failed: {err}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
