package providers

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestFailoverProviderRewritesModelForFallback(t *testing.T) {
	var seen []string
	primary := NewMockProvider("primary", []Model{{ID: "p-model"}}, func(r Request) (Response, error) {
		seen = append(seen, "primary:"+r.Model)
		return Response{}, &HTTPError{StatusCode: 503}
	})
	secondary := NewMockProvider("secondary", []Model{{ID: "s-model"}}, func(r Request) (Response, error) {
		seen = append(seen, "secondary:"+r.Model)
		return Response{Content: "ok"}, nil
	})
	p := NewFailoverProvider(primary, FallbackTarget{Provider: secondary, Model: "s-model"})
	require.Equal(t, "primary", p.Name())
	require.Len(t, p.Models(), 2)
	resp, err := p.Complete(t.Context(), Request{Model: "p-model"})
	require.NoError(t, err)
	require.Equal(t, "ok", resp.Content)
	require.Equal(t, []string{"primary:p-model", "secondary:s-model"}, seen)

	// Stream also fails over (primary now cooling down → straight to secondary).
	ch, err := p.Stream(t.Context(), Request{Model: "p-model"})
	require.NoError(t, err)
	var out string
	for c := range ch {
		out += c.Content
	}
	require.Equal(t, "ok", out)
}

func TestFailoverProviderWithoutFallbacksReturnsPrimary(t *testing.T) {
	primary := NewMockProvider("primary", nil, func(Request) (Response, error) { return Response{}, nil })
	require.Same(t, Provider(primary), NewFailoverProvider(primary))
	require.Same(t, Provider(primary), NewFailoverProvider(primary, FallbackTarget{}))
}
