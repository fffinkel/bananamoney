# BananaMoney

Imports our bank transactions and shows them in one place. It runs on the
[homelab](https://github.com/fffinkel/homelab) cluster at https://bananamoney.mfinkel.net,
which works only at home or over Tailscale.

Capital One comes in through [SimpleFIN Bridge](https://bridge.simplefin.org), every 6
hours or when you press "Import now". SimpleFIN allows about 24 requests a day.

Planned: Santander Portugal through
[Enable Banking](https://enablebanking.com), categorizing, learning from past categories,
Amazon and Glovo receipts from email, and weekly and monthly summaries.

## Run it locally

```sh
BANANAMONEY_PASSWORD=test go run .
```

Then open http://localhost:8080.

| Variable | Default | |
|---|---|---|
| `BANANAMONEY_PASSWORD` | (required) | Password for the login page |
| `BANANAMONEY_DB` | `bananamoney.db` (`/data/bananamoney.db` in the image) | SQLite file |
| `BANANAMONEY_ADDR` | `:8080` | Address to listen on |
| `BANANAMONEY_SIMPLEFIN_URL` | (none: no imports) | SimpleFIN access URL, for Capital One |

## Deploy

Each push to `main` builds `ghcr.io/fffinkel/bananamoney:COMMIT`. To deploy it, set that
tag in [`k8s/bananamoney/resources.yaml`](https://github.com/fffinkel/homelab/blob/main/k8s/bananamoney/resources.yaml)
in homelab and push. Argo CD rolls it out within a few minutes.

The data is one SQLite file on one Pi's disk. Never commit data or secrets: this repo
is public.
