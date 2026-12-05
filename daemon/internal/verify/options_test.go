package verify

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

func TestCommandTimeoutBoundsAnOverrunningCommandByDefault(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		res, err := runStep(t.Context(), Options{}.withDefaults().Policy.CommandTimeout, func(ctx context.Context) (StepResult, error) {
			<-ctx.Done()
			return StepResult{ExitCode: -1}, nil
		})
		if err != nil || res.ExitCode != -1 {
			t.Fatalf("runStep = %+v, %v", res, err)
		}
		if elapsed := time.Since(start); elapsed != DefaultCommandTimeout {
			t.Fatalf("command ended after %v, want the default %v", elapsed, DefaultCommandTimeout)
		}
	})
}

func TestZeroNowDefaultsToTheCurrentInstantInUTC(t *testing.T) {
	t.Parallel()
	before := time.Now()
	got := Options{}.withDefaults().Now
	if got.Before(before) || got.After(time.Now()) || got.Location() != time.UTC {
		t.Fatalf("default Now = %v, want the current instant in UTC", got)
	}
	local := time.Date(2026, 1, 2, 3, 4, 5, 0, time.FixedZone("east", 5*3600))
	if got := (Options{Now: local}).withDefaults().Now; !got.Equal(local) || got.Location() != time.UTC {
		t.Fatalf("Now %v normalized to %v, want the same instant in UTC", local, got)
	}
}

func TestRecipeByteCapBindsTheBaseAndTheHeadCopies(t *testing.T) {
	t.Parallel()
	checkout, opts, _ := verifyFixture(t, map[string]string{"main.go": "package main\n"}, nil)
	capped := opts
	capped.Policy.MaxRecipeBytes = int64(len(trustedRecipeBytes)) - 1
	if _, err := Verify(context.Background(), checkout, capped); !errors.Is(err, ErrRecipeUnreadable) {
		t.Fatalf("base recipe over the cap: Verify = %v, want ErrRecipeUnreadable", err)
	}
	capped.RecipeSource = ConfigRecipe([]byte(trustedRecipeBytes))
	res, err := Verify(context.Background(), checkout, capped)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if !slices.ContainsFunc(res.Findings, func(f Finding) bool { return f.Kind == FindingRecipeDivergence }) {
		t.Fatalf("head copy over the cap: findings = %+v, want a recipe divergence", res.Findings)
	}
}

func TestRecipePathRefusesBackslashAndEmptyOrDotComponents(t *testing.T) {
	t.Parallel()
	for _, p := range []string{`recipes\verify.json`, "recipes//verify.json", "./verify.json", "recipes/./verify.json", "recipes/"} {
		if err := validRecipePath(p); err == nil {
			t.Errorf("validRecipePath(%q) = nil, want a refusal", p)
		}
	}
	if err := validRecipePath(DefaultRecipePath); err != nil {
		t.Errorf("validRecipePath(%q) = %v, want nil", DefaultRecipePath, err)
	}
}
