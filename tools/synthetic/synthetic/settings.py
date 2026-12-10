import os
from dataclasses import dataclass

from synthetic.world import STAFF


@dataclass(frozen=True)
class Settings:
    api_url: str
    token_secret: str
    provider_secret: str

    @classmethod
    def from_env(cls) -> "Settings":
        return cls(
            api_url=os.environ.get("API_URL", "http://127.0.0.1:8090"),
            token_secret=os.environ["TOKEN_SECRET"],
            provider_secret=os.environ["PROVIDER_WEBHOOK_SECRET"],
        )


def staff_roles() -> dict[str, str]:
    return dict(STAFF)
