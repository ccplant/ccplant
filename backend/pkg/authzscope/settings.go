package authzscope

import "context"

type baseSettingsRead struct{ namespace, key string }

// WithBaseSettingsRead is used only by session assembly for the configured
// base layer. This exception cannot be carried to another record or a write.
func WithBaseSettingsRead(ctx context.Context, namespace, key string) context.Context {
	return context.WithValue(ctx, baseSettingsRead{}, baseSettingsRead{namespace, key})
}
func CanReadBaseSettings(ctx context.Context, namespace, key string) bool {
	g, ok := ctx.Value(baseSettingsRead{}).(baseSettingsRead)
	return ok && ctx.Err() == nil && namespace != "" && key != "" && g == (baseSettingsRead{namespace, key})
}
