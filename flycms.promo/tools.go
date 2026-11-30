package promo

// Инструменты для ИИ-агента владельца (api.RegisterTool, магазин v0.7.0 и
// новее): агент, подключённый к MCP магазина с правом plugins:tools, видит
// их как flycms-promo-list_codes, flycms-promo-add_code и
// flycms-promo-delete_code — после того как владелец включил «Инструменты
// для ИИ-агента» на странице плагина. Чтение агент зовёт сразу; заведение
// кода — с предпросмотром (ядро само просит повторить вызов с plan);
// удаление необратимо — ещё и после кнопки владельца в «Агентах».

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/orgflycms/sdk"
)

// maxRub — потолок сумм в целых рублях: *100 не должно переполнить int64
// (скидка хранится в копейках, а в корзине прибавляется к сумме).
const maxRub = math.MaxInt64 / 100

type codeOut struct {
	Code     string `json:"code"`
	Discount int64  `json:"discount_kopecks"`
	MinTotal int64  `json:"min_total_kopecks"`
	Text     string `json:"text"`
	Active   bool   `json:"active"`
}

func registerTools(api sdk.API) {
	api.RegisterTool(sdk.Tool{
		Name:        "list_codes",
		Title:       "Промокоды",
		Description: "Все промокоды магазина: код, скидка и порог суммы корзины в копейках, действует ли.",
		Output:      `{"type":"object","properties":{"codes":{"type":"array","items":{"type":"object"}}},"required":["codes"]}`,
		ReadOnly:    true,
		Handler: func(ctx context.Context, _ json.RawMessage) (any, error) {
			rows, err := api.DB().Query(ctx, "select code, discount, min_total, active from promo_codes order by code")
			if err != nil {
				return nil, err
			}
			codes := []codeOut{}
			for _, m := range rows {
				c := codeOut{Code: m["code"].(string), Discount: m["discount"].(int64), MinTotal: m["min_total"].(int64), Active: m["active"].(bool)}
				c.Text = "−" + api.Money(c.Discount) + " от " + api.Money(c.MinTotal)
				codes = append(codes, c)
			}
			return map[string]any{"codes": codes}, nil
		},
	})

	api.RegisterTool(sdk.Tool{
		Name:        "add_code",
		Title:       "Завести промокод",
		Description: "Завести промокод: скидка фиксированной суммой при корзине не меньше порога. Суммы — целые рубли.",
		Input: `{"type":"object","properties":{
			"code":{"type":"string","description":"код латиницей и цифрами, например SALE1000"},
			"discount_rub":{"type":"integer","minimum":1,"maximum":92233720368547758,"description":"скидка, рубли"},
			"min_total_rub":{"type":"integer","minimum":0,"maximum":92233720368547758,"description":"от суммы корзины, рубли"}},
			"required":["code","discount_rub"],"additionalProperties":false}`,
		Handler: func(ctx context.Context, raw json.RawMessage) (any, error) {
			var in struct {
				Code     string `json:"code"`
				Discount int64  `json:"discount_rub"`
				MinTotal int64  `json:"min_total_rub"`
			}
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, errors.New("аргументы: code — строка, discount_rub и min_total_rub — целые рубли")
			}
			code := strings.ToUpper(strings.TrimSpace(in.Code))
			if !validCode(code) || in.Discount <= 0 || in.MinTotal < 0 || in.Discount > maxRub || in.MinTotal > maxRub {
				return nil, fmt.Errorf("нужны код (латиница и цифры, до 32 знаков), скидка больше нуля и порог не меньше нуля; суммы — целые рубли не больше %d", int64(maxRub))
			}
			// Повтор того же вызова (агент не дождался ответа) не ошибка:
			// такой же код с теми же суммами уже есть — ответ тот же.
			rows, err := api.DB().Query(ctx, `insert into promo_codes (code, discount, min_total) values ($1, $2, $3)
				on conflict (code) do update set code = excluded.code
				where promo_codes.discount = excluded.discount and promo_codes.min_total = excluded.min_total
				returning code`, code, in.Discount*100, in.MinTotal*100)
			if err != nil {
				return nil, err
			}
			if len(rows) == 0 {
				return nil, fmt.Errorf("код %s уже есть с другой скидкой", code)
			}
			api.Log(fmt.Sprintf("агент завёл промокод %s: −%s от %s", code, api.Money(in.Discount*100), api.Money(in.MinTotal*100)))
			return map[string]any{"code": code, "created": true}, nil
		},
	})

	api.RegisterTool(sdk.Tool{
		Name:        "delete_code",
		Title:       "Удалить промокод",
		Description: "Удалить промокод навсегда: покупатели больше не смогут его ввести.",
		Input:       `{"type":"object","properties":{"code":{"type":"string","description":"код из list_codes"}},"required":["code"],"additionalProperties":false}`,
		Destructive: true,
		Handler: func(ctx context.Context, raw json.RawMessage) (any, error) {
			var in struct {
				Code string `json:"code"`
			}
			if err := json.Unmarshal(raw, &in); err != nil || strings.TrimSpace(in.Code) == "" {
				return nil, errors.New("нужен code")
			}
			code := strings.ToUpper(strings.TrimSpace(in.Code))
			rows, err := api.DB().Query(ctx, "delete from promo_codes where code = $1 returning code", code)
			if err != nil {
				return nil, err
			}
			if len(rows) > 0 {
				api.Log("агент удалил промокод " + code)
			}
			return map[string]any{"code": code, "deleted": len(rows) > 0}, nil
		},
	})
}

func validCode(s string) bool {
	if s == "" || len(s) > 32 {
		return false
	}
	for _, c := range s {
		if (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '_' && c != '-' {
			return false
		}
	}
	return true
}
