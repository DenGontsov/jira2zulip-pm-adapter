# jira2zulip-pm-adapter
When a user is tagged in a comment to a task in JIRA - a notification is sent to the PM to the user who was mentioned from "JIRA-Bot" with a link to the task in which the user (~user) was mentioned and the body of the message.

When there are many tasks and a large development is underway, this speeds up the communication time through Zulip for joint production of tasks.

The server is raised to wait for webhooks on GO on port 5000.

---

Когда пользователь отмечен в комментарии к задаче в JIRA - в ЛС пользователю в Zulip, которого упомянули, отправляется уведомление из "JIRA-Bot" со ссылкой на задачу, в которой был упомянут пользователь (~user) и текстом сообщения.

Когда задач много и идет активная разработка, это ускоряет время общения через Zulip для совместного производства.

Сервер поднимается для ожидания вебхуков на GO на порту 5000.

## BUILD
```
git clone https://github.com/DenGontsov/jira2zulip-pm-adapter
cd jira2zulip-pm-adapter/
go build -o jira2zulip-pm-adapter .
```

## CONFIGURATION
Everything is configured through environment variables, nothing needs to be edited in the code before the build.

| Variable | Required | Description |
|----------|----------|-------------|
| `ZULIP_API_URL` | yes | Zulip messages endpoint, e.g. `https://chat.youorg-zulip.tld/api/v1/messages` |
| `ZULIP_BOT_EMAIL` | yes | Email of the JIRA-Bot user in Zulip |
| `ZULIP_API_KEY` | yes | API key of the Zulip bot |
| `ZULIP_EMAIL_DOMAIN` | yes | Domain of Zulip user emails, e.g. `ad.youorg.tld`. A user mentioned as `~user` is notified as `user@ad.youorg.tld` |
| `JIRA_URL` | yes | JIRA base URL, e.g. `https://jira.youorg.tld`. Used for links to tasks |
| `JIRA_USERNAME`, `JIRA_PASSWORD` | no | Technical JIRA user. Only used to get the task key by its ID when the webhook payload has no `issue.key` |
| `WEBHOOK_SECRET` | recommended | If set, requests must have it in the `token` query parameter or the `X-Webhook-Token` header. Without it anybody who can reach the port can send messages as the bot |
| `LISTEN_ADDR` | no | Address to listen on, default `:5000` |

```
export ZULIP_API_URL=https://chat.youorg-zulip.tld/api/v1/messages
export ZULIP_BOT_EMAIL=jira-bot@chat.youorg-zulip.tld
export ZULIP_API_KEY=...
export ZULIP_EMAIL_DOMAIN=ad.youorg.tld
export JIRA_URL=https://jira.youorg.tld
export WEBHOOK_SECRET=...
./jira2zulip-pm-adapter
```

## TECH SPECs
```
1) In Zulip, the user is identified by username@ZULIP_EMAIL_DOMAIN, if you use integration with AD.
2) Create a bot in Zulip. A technical user in JIRA is only needed if your JIRA webhook doesn't send the issue key (then it is requested by the task ID).
3) Create a webhook in JIRA (comment created/updated) that looks at http://<host>:5000/api?token=<WEBHOOK_SECRET>
4) Mentions of the forms `[~user]` and `~user` are supported, user names may contain dots (`name.surname`). Every mentioned user gets a message, except the comment author.
```

## TESTS
```
go test ./...
```
