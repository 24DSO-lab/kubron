# Copyright 2026 The Kubron Authors
# SPDX-License-Identifier: Apache-2.0

"""Create sample Teams and register the current cluster through Kubron's Web RPC."""

import http.cookiejar
import json
import secrets
import sys
import urllib.error
import urllib.request
from pathlib import Path

BASE_URL = "http://127.0.0.1:8080"
ADMIN_USERNAME = "demo-admin"


class KubronRPC:
    def __init__(self) -> None:
        self.cookies = http.cookiejar.CookieJar()
        self.opener = urllib.request.build_opener(
            urllib.request.HTTPCookieProcessor(self.cookies)
        )
        self.csrf_token = ""

    def call(self, method: str, args: list) -> object:
        headers = {
            "Content-Type": "application/json",
            "Origin": BASE_URL,
        }
        if self.csrf_token:
            headers["X-CSRF-Token"] = self.csrf_token

        request = urllib.request.Request(
            f"{BASE_URL}/api/rpc/{method}",
            data=json.dumps(args).encode("utf-8"),
            headers=headers,
            method="POST",
        )
        try:
            with self.opener.open(request, timeout=30) as response:
                self.csrf_token = (
                    response.headers.get("X-CSRF-Token") or self.csrf_token
                )
                payload = json.loads(response.read())
        except urllib.error.HTTPError as error:
            body = error.read().decode("utf-8", errors="replace")
            raise RuntimeError(
                f"RPC {method} returned HTTP {error.code}: {body}"
            ) from error

        if payload.get("error"):
            error = payload["error"]
            raise RuntimeError(
                f"RPC {method} failed: {error.get('code')}: "
                f"{error.get('message')}"
            )
        return payload.get("result")


def main() -> None:
    if len(sys.argv) != 3:
        raise SystemExit(
            "usage: bootstrap.py ADMIN_PASSWORD_FILE MEMBER_CREDENTIALS_FILE"
        )

    password = Path(sys.argv[1]).read_text(encoding="utf-8").strip()
    if not password:
        raise SystemExit("the demo administrator password file is empty")

    operator_password = secrets.token_urlsafe(24)
    viewer_password = secrets.token_urlsafe(24)

    api = KubronRPC()
    api.call("Login", [ADMIN_USERNAME, password])

    platform = api.call("CreateTeam", ["Platform"])
    development = api.call("CreateTeam", ["Development"])

    api.call("CreateUser", ["demo-operator", operator_password, "user"])
    api.call("CreateUser", ["demo-viewer", viewer_password, "user"])

    users = api.call("ListUsers", [])
    users_by_name = {user["username"]: user for user in users}

    platform_id = platform["id"]
    development_id = development["id"]

    api.call(
        "SetTeamMember",
        [platform_id, users_by_name[ADMIN_USERNAME]["id"], "admin"],
    )
    api.call(
        "SetTeamMember",
        [platform_id, users_by_name["demo-operator"]["id"], "operator"],
    )
    api.call(
        "SetTeamMember",
        [platform_id, users_by_name["demo-viewer"]["id"], "user"],
    )
    api.call(
        "SetTeamMember",
        [development_id, users_by_name["demo-operator"]["id"], "admin"],
    )
    api.call(
        "SetTeamMember",
        [development_id, users_by_name["demo-viewer"]["id"], "user"],
    )

    cluster = api.call(
        "AddInClusterToTeam",
        [
            platform_id,
            {
                "displayName": "Killercoda Demo Cluster",
                "icon": "",
                "color": "",
                "environment": "Demo",
                "defaultNamespace": "default",
                "contextName": "killercoda",
            },
        ],
    )

    Path(sys.argv[2]).write_text(
        "demo-operator (Platform: operator, Development: admin)\n"
        f"Password: {operator_password}\n\n"
        "demo-viewer (Platform: user, Development: user)\n"
        f"Password: {viewer_password}\n",
        encoding="utf-8",
    )

    print("Sample organization created:")
    print("  Teams: Platform, Development")
    print("  Members: demo-admin (admin), demo-operator (operator/admin), demo-viewer (user)")
    print(
        "  Cluster registered in Platform: "
        + str(cluster.get("displayName", "Killercoda Demo Cluster"))
    )


if __name__ == "__main__":
    main()
