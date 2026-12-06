// Package stormedo is the official Go SDK for Stormedo, which sends HTTP
// requests now, later, or on a schedule, with durable retries. It also
// verifies the signed deliveries Stormedo sends; see [DeliveryVerifier].
//
// Import it with an explicit name, since the module path ends in "go":
//
//	import stormedo "github.com/stormedo/sdk/go"
//
// Create one client per project token and reuse it:
//
//	client, err := stormedo.New(os.Getenv("STORMEDO_TOKEN"))
//	if err != nil {
//		return err
//	}
//	request, err := client.Send(ctx, "https://example.com/webhook", stormedo.SendOptions{
//		Body:  map[string]any{"event": "created"},
//		Delay: 5 * time.Minute,
//	})
//
// Invalid input fails before any request with an error that wraps
// [ErrInvalidInput]. Every other failure is an [*Error] with a stable Code,
// the HTTP status, and the API request ID.
//
// Enum-like response fields such as [RequestStatus] accept any string, so a
// value added to the API later does not need an SDK release. Keep a default
// branch when switching on them.
package stormedo
