package entities

import "testing"

func testNotification() *Notification {
	return NewNotification("notification-1", "user-1", "subscription-1", "title", "body", NotificationTypeManual)
}

func TestNotificationStateMachineDeliveredThenClicked(t *testing.T) {
	n := testNotification()
	if err := n.MarkDelivered(); err != nil {
		t.Fatal(err)
	}
	deliveredAt := n.DeliveredAt()
	if deliveredAt == nil || n.Status() != NotificationStatusDelivered {
		t.Fatalf("unexpected delivered state: %s", n.Status())
	}
	if err := n.MarkDelivered(); err != nil {
		t.Fatalf("idempotent delivery: %v", err)
	}
	if n.DeliveredAt() != deliveredAt {
		t.Fatal("duplicate delivery changed the delivery timestamp")
	}
	if err := n.MarkClicked(); err != nil {
		t.Fatal(err)
	}
	if n.Status() != NotificationStatusClicked || n.ClickedAt() == nil || !n.IsDelivered() {
		t.Fatalf("unexpected clicked state: %s", n.Status())
	}
	if err := n.MarkClicked(); err != nil {
		t.Fatalf("idempotent click: %v", err)
	}
	if err := n.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestNotificationStateMachineRejectsClickBeforeDelivery(t *testing.T) {
	n := testNotification()
	if err := n.MarkClicked(); err == nil {
		t.Fatal("pending notification was clicked")
	}
	if n.Status() != NotificationStatusPending || n.ClickedAt() != nil {
		t.Fatal("rejected click mutated notification")
	}
}

func TestNotificationStateMachineTerminalStatesAreExclusive(t *testing.T) {
	t.Run("failed", func(t *testing.T) {
		n := testNotification()
		if err := n.MarkFailed("push rejected"); err != nil {
			t.Fatal(err)
		}
		if err := n.MarkDelivered(); err == nil {
			t.Fatal("failed notification was delivered")
		}
		if err := n.MarkClicked(); err == nil {
			t.Fatal("failed notification was clicked")
		}
		if !n.HasFailed() || n.DeliveredAt() != nil || n.ClickedAt() != nil {
			t.Fatal("failed state is not exclusive")
		}
		if err := n.Validate(); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("delivered", func(t *testing.T) {
		n := testNotification()
		if err := n.MarkDelivered(); err != nil {
			t.Fatal(err)
		}
		if err := n.MarkFailed("late failure"); err == nil {
			t.Fatal("delivered notification became failed")
		}
		if n.Status() != NotificationStatusDelivered || n.ErrorMessage() != nil {
			t.Fatal("rejected failure mutated notification")
		}
	})
}

func TestNotificationStateMachineRequiresFailureReason(t *testing.T) {
	n := testNotification()
	if err := n.MarkFailed(""); err == nil {
		t.Fatal("empty failure reason accepted")
	}
	if n.Status() != NotificationStatusPending {
		t.Fatal("invalid failure mutated notification")
	}
}
