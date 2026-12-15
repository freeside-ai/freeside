# The Taper Orbit Gets A Thicker Left Tip

Work unit: #4783. The owner chose the drawing and its scope on 15 December
2026.

This note amends the drawing in `2026-12-14-1331-a1-taper-mark.md`. Its
one-master rule stands: every generated asset still reads
`app/Apps/macOS/FreesideTaperMono.svg`.

## Decision

The orbit's left tip is thicker on every asset that draws the mark. At
100 px and below, the old tip faded into a broken hairline. Only the left
tip changed: its start, the first control point, the last curve's second
control point and end, which widen the tip's outer edge, and a short
closing curve that gives the tip a blunt edge. The F, the detached
spindle, the satellite, and the orbit's right sweep are unchanged, so the
menu bar badge keeps its clear ring with no drawing change.

Chose a thicker taper over two options the owner set aside:

- **Rounding the F's and the spindle's corners.** The owner kept their
  sharp cuts.
- **Supersampling alone.** A better reduction keeps more of a hairline's
  coverage but leaves the drawn tip as thin as before, and the menu mark,
  README logos, and favicon would gain nothing from it.

## One Master, Not An Icon-Only Orbit

#4783 first asked for the thicker orbit on the production icon only,
substituted into the master at build time. The owner corrected that before
work started: the thicker orbit goes into the master, so the production
icon, the development icon, the menu mark, and the README logos all draw
it. A second orbit would have broken the one-master rule for one asset.

The 16 px favicon keeps its own fitted cut, as it did before. Its orbit
takes the master's left-tip changes scaled to its 16-unit grid, which
roughly doubles the tip's coverage at 16 px. The owner reviews that shape
in the PR; it was derived, not drawn.

## Only The Production Icon Supersamples

The production generator renders the mark at 16× (12,128 px), reduces it to
758 px with a Mitchell filter, and composites it onto the ground. The
owner kept supersampling to the production icon. The development icon and
the menu mark keep their single render, and at their display sizes the
thicker orbit alone keeps the tip continuous.

Revisit when the mark's drawing changes again, or when a small asset shows
the tip breaking at its display size.
