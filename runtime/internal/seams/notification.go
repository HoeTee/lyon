package seams

import "encoding/json"

// Keep model output, tool arguments and prompts out of outbound summaries.
func TurnNotification(t Turn) NotificationItem {
	if t.Status != "SUCCEEDED" && t.Status != "FAILED" && t.Status != "COMPLETED" {
		return NotificationItem{}
	}
	kind := "turn.succeeded"
	if t.Status == "FAILED" {
		kind = "turn.failed"
	}
	payload, _ := json.Marshal(map[string]string{"thread_id": t.ThreadID, "turn_id": t.TurnID, "status": t.Status, "summary": "Task " + t.Status})
	return NotificationItem{NotifID: kind + ":" + t.TurnID, UserID: t.UserID, EventKind: kind, Payload: payload}
}

func InteractionNotification(i Interaction) NotificationItem {
	if i.Status != "" && i.Status != "PENDING" {
		return NotificationItem{}
	}
	payload, _ := json.Marshal(map[string]string{"thread_id": i.ThreadID, "turn_id": i.TurnID, "interaction_id": i.InteractionID, "kind": i.Kind, "summary": "Task needs your input"})
	return NotificationItem{NotifID: "interaction.pending:" + i.InteractionID, UserID: i.UserID, EventKind: "interaction.pending", Payload: payload}
}
