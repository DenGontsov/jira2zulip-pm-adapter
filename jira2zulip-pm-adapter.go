package main

import (
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"
)

// Конфигурация читается из переменных окружения (см. README).
type config struct {
	ZulipAPIURL      string // ZULIP_API_URL, например https://chat.youorg-zulip.tld/api/v1/messages
	ZulipBotEmail    string // ZULIP_BOT_EMAIL
	ZulipAPIKey      string // ZULIP_API_KEY
	ZulipEmailDomain string // ZULIP_EMAIL_DOMAIN, например ad.youorg.tld
	JiraURL          string // JIRA_URL, например https://jira.youorg.tld
	JiraUsername     string // JIRA_USERNAME (нужен только если вебхук не содержит issue.key)
	JiraPassword     string // JIRA_PASSWORD
	WebhookSecret    string // WEBHOOK_SECRET (необязателен, но настоятельно рекомендуется)
	ListenAddr       string // LISTEN_ADDR, по умолчанию :5000
}

func loadConfig() (config, error) {
	c := config{
		ZulipAPIURL:      os.Getenv("ZULIP_API_URL"),
		ZulipBotEmail:    os.Getenv("ZULIP_BOT_EMAIL"),
		ZulipAPIKey:      os.Getenv("ZULIP_API_KEY"),
		ZulipEmailDomain: os.Getenv("ZULIP_EMAIL_DOMAIN"),
		JiraURL:          strings.TrimRight(os.Getenv("JIRA_URL"), "/"),
		JiraUsername:     os.Getenv("JIRA_USERNAME"),
		JiraPassword:     os.Getenv("JIRA_PASSWORD"),
		WebhookSecret:    os.Getenv("WEBHOOK_SECRET"),
		ListenAddr:       os.Getenv("LISTEN_ADDR"),
	}
	if c.ListenAddr == "" {
		c.ListenAddr = ":5000"
	}
	var missing []string
	for name, val := range map[string]string{
		"ZULIP_API_URL":      c.ZulipAPIURL,
		"ZULIP_BOT_EMAIL":    c.ZulipBotEmail,
		"ZULIP_API_KEY":      c.ZulipAPIKey,
		"ZULIP_EMAIL_DOMAIN": c.ZulipEmailDomain,
		"JIRA_URL":           c.JiraURL,
	} {
		if val == "" {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return c, fmt.Errorf("не заданы обязательные переменные окружения: %s", strings.Join(missing, ", "))
	}
	return c, nil
}

type app struct {
	cfg    config
	client *http.Client
}

// maxWebhookBody ограничивает размер тела вебхука.
const maxWebhookBody = 1 << 20 // 1 MiB

// Формат вебхука JIRA, используются только нужные поля.
type webhookPayload struct {
	Issue *struct {
		Key string `json:"key"`
	} `json:"issue"`
	Comment *struct {
		Self   string `json:"self"`
		Body   string `json:"body"`
		Author struct {
			Name string `json:"name"`
		} `json:"author"`
	} `json:"comment"`
}

// Функция для отправки сообщения в Zulip
func (a *app) sendToZulip(toUsername, content string) error {
	form := url.Values{}
	form.Set("type", "private")
	form.Set("to", toUsername+"@"+a.cfg.ZulipEmailDomain)
	form.Set("content", content)

	req, err := http.NewRequest(http.MethodPost, a.cfg.ZulipAPIURL, strings.NewReader(form.Encode()))
	if err != nil {
		return fmt.Errorf("ошибка при создании запроса к Zulip: %w", err)
	}
	req.SetBasicAuth(a.cfg.ZulipBotEmail, a.cfg.ZulipAPIKey)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := a.client.Do(req)
	if err != nil {
		return fmt.Errorf("ошибка при отправке запроса в Zulip: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("ошибка при чтении ответа от Zulip: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("Zulip вернул %s: %s", resp.Status, strings.TrimSpace(string(body)))
	}
	return nil
}

var issueIDRe = regexp.MustCompile(`/issue/(\d+)`)

// Функция для извлечения ID задачи из URL комментария
func extractIssueID(issueURL string) (string, error) {
	matches := issueIDRe.FindStringSubmatch(issueURL)
	if len(matches) < 2 {
		return "", fmt.Errorf("не удалось извлечь ID задачи из URL")
	}
	return matches[1], nil
}

// Функция для извлечения ключа задачи из JIRA API
func (a *app) fetchIssueKey(issueID string) (string, error) {
	if a.cfg.JiraUsername == "" || a.cfg.JiraPassword == "" {
		return "", fmt.Errorf("в вебхуке нет issue.key, а JIRA_USERNAME/JIRA_PASSWORD не заданы")
	}

	req, err := http.NewRequest(http.MethodGet, a.cfg.JiraURL+"/rest/api/2/issue/"+url.PathEscape(issueID), nil)
	if err != nil {
		return "", fmt.Errorf("ошибка при создании запроса к JIRA: %w", err)
	}
	req.SetBasicAuth(a.cfg.JiraUsername, a.cfg.JiraPassword)

	resp, err := a.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("ошибка при отправке запроса к JIRA: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("не удалось получить данные задачи, статус: %s", resp.Status)
	}

	var issueData struct {
		Key string `json:"key"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxWebhookBody)).Decode(&issueData); err != nil {
		return "", fmt.Errorf("ошибка разбора JSON-ответа от JIRA: %w", err)
	}
	if issueData.Key == "" {
		return "", fmt.Errorf("ключ задачи отсутствует в ответе JIRA")
	}
	return issueData.Key, nil
}

// Упоминание в JIRA: [~user] или ~user. В имени допустимы точки и @ (логины вида
// имя.фамилия), но не в конце, чтобы не захватить точку в конце предложения.
var mentionRe = regexp.MustCompile(`\[~([^\]\s]+)\]|~([A-Za-z_](?:[A-Za-z0-9_.@-]*[A-Za-z0-9_@])?)`)

// Функция для извлечения имён пользователей из комментария: без повторов, в порядке появления.
func extractMentionedUsers(commentBody string) []string {
	var users []string
	seen := map[string]bool{}
	for _, m := range mentionRe.FindAllStringSubmatch(commentBody, -1) {
		name := m[1]
		if name == "" {
			name = m[2]
		}
		key := strings.ToLower(name)
		if name == "" || seen[key] {
			continue
		}
		seen[key] = true
		users = append(users, name)
	}
	return users
}

func writeJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func (a *app) authorized(r *http.Request) bool {
	if a.cfg.WebhookSecret == "" {
		return true
	}
	got := r.URL.Query().Get("token")
	if got == "" {
		got = r.Header.Get("X-Webhook-Token")
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(a.cfg.WebhookSecret)) == 1
}

// Обработка вебхука
func (a *app) handleWebhook(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "Метод не поддерживается")
		return
	}
	if !a.authorized(r) {
		writeError(w, http.StatusUnauthorized, "Неверный или отсутствующий токен")
		return
	}

	var data webhookPayload
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxWebhookBody)).Decode(&data); err != nil {
		writeError(w, http.StatusBadRequest, "Получены некорректные данные")
		return
	}
	if data.Comment == nil {
		writeError(w, http.StatusBadRequest, "Отсутствует или неверный формат поля 'comment'")
		return
	}
	comment := data.Comment
	if comment.Body == "" {
		writeError(w, http.StatusBadRequest, "Отсутствует или неверный формат поля 'body' в 'comment'")
		return
	}
	if comment.Author.Name == "" {
		writeError(w, http.StatusBadRequest, "Отсутствует или неверный формат поля 'name' в 'author'")
		return
	}

	mentioned := extractMentionedUsers(comment.Body)
	if len(mentioned) == 0 {
		writeError(w, http.StatusBadRequest, "Не найдено упомянутое имя пользователя в комментарии")
		return
	}

	// Ключ задачи есть в вебхуке не всегда (зависит от версии JIRA), тогда берём его из API.
	var issueKey string
	if data.Issue != nil && data.Issue.Key != "" {
		issueKey = data.Issue.Key
	} else {
		if comment.Self == "" {
			writeError(w, http.StatusBadRequest, "Отсутствует или неверный формат поля 'self' в 'comment'")
			return
		}
		issueID, err := extractIssueID(comment.Self)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		issueKey, err = a.fetchIssueKey(issueID)
		if err != nil {
			log.Printf("Ошибка получения ключа задачи %s: %v", issueID, err)
			writeError(w, http.StatusBadGateway, "Не удалось получить ключ задачи из JIRA")
			return
		}
	}

	content := fmt.Sprintf(
		"**%s упомянул вас в комментарии к задаче** [%s](%s/browse/%s):\n\n%s",
		comment.Author.Name,
		issueKey,
		a.cfg.JiraURL,
		issueKey,
		comment.Body,
	)

	var sent, failed []string
	for _, user := range mentioned {
		if strings.EqualFold(user, comment.Author.Name) {
			continue // не уведомляем автора о самоупоминании
		}
		if err := a.sendToZulip(user, content); err != nil {
			log.Printf("Не удалось отправить уведомление пользователю %s (%s): %v", user, issueKey, err)
			failed = append(failed, user)
		} else {
			log.Printf("Уведомление пользователю %s отправлено (%s)", user, issueKey)
			sent = append(sent, user)
		}
	}

	switch {
	case len(sent) == 0 && len(failed) == 0:
		writeJSON(w, http.StatusOK, map[string]interface{}{"status": "Нет получателей, кроме автора комментария"})
	case len(sent) == 0:
		writeJSON(w, http.StatusBadGateway, map[string]interface{}{"error": "Не удалось отправить сообщение в Zulip", "failed": failed})
	default:
		writeJSON(w, http.StatusOK, map[string]interface{}{"status": "Сообщение отправлено в Zulip", "sent": sent, "failed": failed})
	}
}

func main() {
	cfg, err := loadConfig()
	if err != nil {
		log.Fatalf("Ошибка конфигурации: %v\n", err)
	}
	if cfg.WebhookSecret == "" {
		log.Printf("ВНИМАНИЕ: WEBHOOK_SECRET не задан, вебхук доступен без аутентификации\n")
	}

	a := &app{cfg: cfg, client: &http.Client{Timeout: 15 * time.Second}}

	mux := http.NewServeMux()
	mux.HandleFunc("/api", a.handleWebhook)

	srv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	log.Printf("Автор: den@gontsov.net \n")
	log.Printf("Дополнительная информация и использование: https://github.com/DenGontsov/jira2zulip-pm-adapter \n")
	log.Printf("Сервер запущен на %s...\n", cfg.ListenAddr)
	if err := srv.ListenAndServe(); err != nil {
		log.Fatalf("Ошибка запуска сервера: %v\n", err)
	}
}
