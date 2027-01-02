# BananaMoney

Imports our bank transactions and shows them in one place. It runs on the
[homelab](https://github.com/fffinkel/homelab) cluster at https://bananamoney.mfinkel.net,
which works only at home or over Tailscale.

- **Capital One** comes in through [SimpleFIN Bridge](https://bridge.simplefin.org), every 6
  hours or when you press "Import now". SimpleFIN allows about 24 requests a day.
- **Santander Portugal** comes in through [Enable Banking](https://enablebanking.com), every
  8 hours or when you press "Import now", at most once an hour: banks may refuse more than
  4 requests a day. Press "Connect Santander" once to give consent at the bank. It lasts
  179 days, and the page warns you two weeks before it ends.

Pages:

- **Transactions**: everything imported, newest first, 100 to a page. Pick a category on each one; it
  saves straight away. "Uncategorized" shows only the ones left to do, each with a
  suggested category: the one you most often gave the same merchant before, or the one an
  "Always suggest" rule in Settings names.
- **Categorize**: one uncategorized transaction at a time. Swipe right (or →) to accept
  the suggestion, left (or ←) to skip, or tap a category. Number keys pick categories,
  and Z undoes. "Search Google" (or G) looks up the merchant in a new tab.
- **Duplicates**: each import compares the bank's list with what's saved for the same
  dates (all but the first 3 days of the range). A saved transaction the bank no longer
  lists, such as one it renumbered, is shown in red as "Removed upstream", with a Delete
  button. Only those can be deleted. If the bank lists one again, the mark goes. Nothing
  is marked if the bank's list looks incomplete.
- **Dates**: click a transaction's date to change it. The bank's date is kept, and one
  click puts it back. Imports never change a saved transaction, so the new date stays.
- **Explore**: filter transactions by categories (any of the ticked ones, or any whose
  name contains some text), dates, and money in or out, with the totals of what matches
  and each matching category's money in minus money out.
- **Balance**: pick a month and check it against rules:
  - Money moved between your own accounts nets to zero. It lists each category with
    "transfer" in its name, with its net in each currency.
  - The "Bills - fixed" category comes to exactly the number set for each currency in
    Settings.

  Each links to its transactions.
- **Categories**: add, rename, describe and delete categories, and mark the fixed costs,
  like rent, that come whatever you do. Deleting one leaves its transactions uncategorized.
- **Settings**: your own names for accounts, shown instead of the bank's, and merchants
  to get no suggestions for, like Amazon, whose purchases are always different. Also
  merchants to always suggest a category for, which you pick; this wins over "no suggestions".
  And what the "Bills - fixed" category should come to each month, per currency.

Planned: Amazon and Glovo receipts from email, and weekly and monthly summaries.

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
| `BANANAMONEY_URL` | `http://localhost:8080` | Address you open it at. The bank sends you back here |
| `BANANAMONEY_SIMPLEFIN_URL` | (none: no Capital One) | SimpleFIN access URL |
| `BANANAMONEY_ENABLEBANKING_APP_ID` | (none: no Santander) | Enable Banking application ID |
| `BANANAMONEY_ENABLEBANKING_KEY` | | Its private key, as PEM text |
| `BANANAMONEY_NTFY_TOPIC` | (none: no notifications) | [ntfy](https://ntfy.sh) topic told about new transactions. Counts only, never amounts |
| `BANANAMONEY_NTFY_SERVER` | `https://ntfy.sh` | ntfy server |

## Deploy

Each push to `main` builds `ghcr.io/fffinkel/bananamoney:COMMIT`. To deploy it, set that
tag in [`k8s/bananamoney/resources.yaml`](https://github.com/fffinkel/homelab/blob/main/k8s/bananamoney/resources.yaml)
in homelab and push. Argo CD rolls it out within a few minutes.

The data is one SQLite file on one Pi's disk. Never commit data or secrets: this repo
is public.

## Backups

`bananamoney snapshot FILE` writes a consistent copy of the database to `FILE` and
checks it, while the app keeps running. It never changes the database. Homelab runs it
each night and uploads the copy, encrypted, with [restic](https://restic.net); see
`k8s/bananamoney/backup.yaml` there for the schedule and how to restore.
