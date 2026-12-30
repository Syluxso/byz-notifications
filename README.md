# byz-notifications

Go rewrite of the Byzantine notifications service (`Syluxso/byz_notifications`, port `8081`) built on [`byz-platform`](https://github.com/Syluxso/byz-platform).

Capabilities (drop-in replacement against the existing `notifications` Postgres schema):

- In-app notifications and live Server-Sent Events (`/api/v1/notifications` and deprecated `/api/notifications`).
- Per-organization transactional email via SendGrid and MailerSend with AES-GCM encrypted credentials.
- Kafka consumers (`byz.iam.user`, `byz.notifications.intent`) with transactional deduplication in `notifications.processed_events`.
