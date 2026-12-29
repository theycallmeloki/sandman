package placement

// Exact integer/fixed-point scoring arithmetic and duration formatting.
//
// Comparisons and rounding use arbitrary-width integer arithmetic so large
// byte/rate products never overflow and half-up rounding stays exact.

import (
	"fmt"
	"math/big"
	"time"
)

type placementFraction struct {
	num int64
	den int64
}

func (f placementFraction) String() string {
	return fmt.Sprintf("%d/%d", f.num, f.den)
}

func (f placementFraction) basisPoints() int {
	return placementRoundHalfUp(f.num, 10000, f.den)
}

func cmpPlacementFraction(a, b placementFraction) int {
	// Exact cross-multiplication, arbitrary-width so large byte/rate
	// products can never overflow.
	left := new(big.Int).Mul(big.NewInt(a.num), big.NewInt(b.den))
	right := new(big.Int).Mul(big.NewInt(b.num), big.NewInt(a.den))
	return left.Cmp(right)
}

func placementRoundHalfUp(num, mul, den int64) int {
	if den <= 0 {
		return 0
	}
	if num <= 0 || mul <= 0 {
		return 0
	}
	n := new(big.Int).Mul(big.NewInt(num), big.NewInt(mul))
	d := big.NewInt(den)
	n.Add(n, new(big.Int).Rsh(d, 1))
	n.Quo(n, d)
	return int(n.Int64())
}

func placementLowerBetterFractionPoints(x, min, max placementFraction, weight int) int {
	if cmpPlacementFraction(min, max) == 0 {
		return weight
	}
	// (max - x) / (max - min) in exact integer arithmetic:
	// max=a/b, min=c/d, x=e/f => (a*f - e*b)*d / (f*(a*d - c*b)).
	a, b := big.NewInt(max.num), big.NewInt(max.den)
	c, d := big.NewInt(min.num), big.NewInt(min.den)
	e, f := big.NewInt(x.num), big.NewInt(x.den)
	num := new(big.Int).Mul(a, f)
	num.Sub(num, new(big.Int).Mul(e, b))
	num.Mul(num, d)
	den := new(big.Int).Mul(a, d)
	den.Sub(den, new(big.Int).Mul(c, b))
	den.Mul(den, f)
	if den.Sign() <= 0 {
		return 0
	}
	num.Mul(num, big.NewInt(int64(weight)))
	num.Add(num, new(big.Int).Rsh(den, 1))
	num.Quo(num, den)
	return int(num.Int64())
}

func placementDurationText(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	if d < time.Second {
		return fmt.Sprintf("%dms", d/time.Millisecond)
	}
	return d.Round(time.Second).String()
}
