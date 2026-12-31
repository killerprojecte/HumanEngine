//go:build wasip1

package main

import (
	"strconv"

	"github.com/killerprojecte/HumanEngine/backend/internal/jsjson"
	snow "github.com/killerprojecte/HumanEngine/backend/plugins/snowluma/core"
)

// An empty grab request is rejected by LumaQwQ before its wallet service is
// invoked. Distinguish that validation response from unknown actions without
// using an application-name allowlist or supplying any target or wallet data.
func redBagProbe() any {
	return map[string]any{"action": "grab_red_bag", "params": map[string]any{}}
}

func redBagProbeResult(response *jsjson.Object) any {
	supported := get(response, "status") == "failed" &&
		get(response, "retcode") == float64(1400) &&
		(str(response, "message") == "Invalid param message_id: expected message_id or pc_body" ||
			str(response, "wording") == "Invalid param message_id: expected message_id or pc_body")
	return map[string]any{"supported": supported}
}

func redBagClaim(in *jsjson.Object) any {
	// OneBot message_id is a signed int32, resolved by the peer's own message
	// store. Never accept raw pc_body, a target override or wallet agreement.
	id, err := strconv.ParseInt(str(in, "message"), 10, 32)
	if err != nil || id == 0 {
		return nil
	}
	return map[string]any{"action": "grab_red_bag", "params": map[string]any{
		"message_id": id, "auto_accept_agreement": false,
	}}
}

func redBagReceipt(in *jsjson.Object) any {
	response := obj(get(in, "response"))
	if get(response, "status") != "ok" || get(response, "retcode") != float64(0) {
		code, _ := get(response, "retcode").(float64)
		status := "failed"
		if code == 1404 || code == 1501 {
			status = "unsupported"
		}
		return map[string]any{"status": status, "retcode": code}
	}
	data := obj(get(response, "data"))
	result, ok := get(data, "result").(float64)
	if !ok {
		return map[string]any{"status": "unknown"}
	}
	received := obj(get(data, "received"))
	amountText := str(received, "amount")
	amount, err := strconv.ParseUint(amountText, 10, 64)
	receiver, valid := snow.RawID(get(received, "recv_uin"))
	if result == 0 && valid && receiver == str(in, "account") && err == nil && amount > 0 {
		return map[string]any{"status": "claimed", "resultCode": result, "amountFen": amountText}
	}
	return map[string]any{"status": "not_confirmed", "resultCode": result}
}
