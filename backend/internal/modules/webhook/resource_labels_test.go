package webhook

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"github.com/takutakahashi/agentapi-proxy/internal/domain/entities"
)

func TestWebhookLabelsRoundTrip(t *testing.T) {
	repo := &createStatusWebhookRepository{}
	controller := NewWebhookController(repo)
	body, err := json.Marshal(CreateWebhookRequest{
		Name: "Addon webhook", Type: entities.WebhookTypeCustom,
		Triggers: []TriggerRequest{{Name: "all"}},
		Labels:   map[string]string{"ccplant.io/addon": "review", "ccplant.io/addon-instance": "instance-1"},
	})
	require.NoError(t, err)
	e := echo.New()
	recorder := httptest.NewRecorder()
	ctx := e.NewContext(httptest.NewRequest(http.MethodPost, "/webhooks", bytes.NewReader(body)), recorder)
	ctx.Request().Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	require.NoError(t, authenticatedCreate(controller, ctx))
	require.Equal(t, "review", repo.created.Labels()["ccplant.io/addon"])
	var response WebhookResponse
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &response))
	require.Equal(t, "instance-1", response.Labels["ccplant.io/addon-instance"])
}
