<script lang="ts">
	import { buildCaseChart, formatUtcSeconds, readingRows, rangeLabels, type Snapshot } from './cases.ts';
	import { formatTemp, formatUtc } from './shipments.ts';

	let { snapshot }: { snapshot: Snapshot } = $props();

	const model = $derived(buildCaseChart(snapshot));
	const rows = $derived(readingRows(snapshot));
	const outside = $derived(rows.filter((r) => r.range !== 'in').length);
	// Distinguishable without colour alone: each sensor also gets a dash pattern.
	const strokes = ['#0b4f6c', '#7a4b00', '#5b2a86', '#1d6b3a'];
	const dashes = ['', '6 3', '2 3', '10 3 2 3'];
	const p = $derived(snapshot.profile);
	const plotRight = $derived(model.box.width - model.box.right);
	const plotBottom = $derived(model.box.height - model.box.bottom);
</script>

<figure class="chart case-chart">
	<svg viewBox="0 0 {model.box.width} {model.box.height}" role="img" aria-labelledby="case-chart-title case-chart-desc">
		<title id="case-chart-title">Frozen evidence for {snapshot.shipment.reference}, captured {formatUtc(snapshot.capturedAt)}</title>
		<desc id="case-chart-desc">
			The shaded band is the allowed range {formatTemp(p.minCMilli)} to {formatTemp(p.maxCMilli)}. Hatched areas are gaps without
			readings. The strips below the plot mark door-open stretches and excursion episodes. The table after the chart lists every
			reading.
		</desc>
		<defs>
			<pattern id="gap-hatch" width="6" height="6" patternUnits="userSpaceOnUse" patternTransform="rotate(45)">
				<rect width="6" height="6" fill="#d5dde3" fill-opacity="0.4" />
				<line x1="0" y1="0" x2="0" y2="6" stroke="#4f5d68" stroke-width="1.5" stroke-opacity="0.5" />
			</pattern>
		</defs>
		<rect class="band" x={model.box.left} y={model.band.y} width={plotRight - model.box.left} height={model.band.height} />
		{#each model.yTicks as t (t.pos)}
			<line class="grid" x1={model.box.left} x2={plotRight} y1={t.pos} y2={t.pos} />
			<text class="tick" x={model.box.left - 6} y={t.pos + 4} text-anchor="end">{t.label}</text>
		{/each}
		{#each model.gaps as g, i (i)}
			<rect class="gap" x={g.x} y={model.box.top} width={g.width} height={plotBottom - model.box.top}><title>{g.label}</title></rect>
		{/each}
		<line class="limit" x1={model.box.left} x2={plotRight} y1={model.maxLimitY} y2={model.maxLimitY} />
		<line class="limit" x1={model.box.left} x2={plotRight} y1={model.minLimitY} y2={model.minLimitY} />
		{#each model.series as s, i (s.serial + i)}
			<path d={s.line} fill="none" stroke={strokes[i % strokes.length]} stroke-width="1.5" stroke-dasharray={dashes[i % dashes.length]} />
		{/each}
		<text class="tick" x={model.box.left - 6} y={model.doorY + 4} text-anchor="end">door</text>
		{#each model.doors as d, i (i)}
			<rect class="door" x={d.x} y={model.doorY - 4} width={d.width} height="8"><title>{d.label}</title></rect>
		{/each}
		<text class="tick" x={model.box.left - 6} y={model.episodeY + 4} text-anchor="end">excursion</text>
		{#each model.episodes as e, i (i)}
			<rect class="episode-{e.direction}" x={e.x} y={model.episodeY - 4} width={e.width} height="8"><title>{e.label}</title></rect>
		{/each}
		{#each model.xTicks as t (t.pos)}
			<text class="tick" x={t.pos} y={model.box.height - 4} text-anchor="middle">{t.label}</text>
		{/each}
		<text class="tick" x={model.box.left - 6} y={model.box.top - 2} text-anchor="end">°C</text>
	</svg>
	<figcaption>
		<ul class="legend">
			<li><span class="swatch" style="background:#1d6b3a;opacity:0.25"></span>Allowed range</li>
			<li><span class="swatch" style="background:repeating-linear-gradient(45deg,#4f5d68 0 2px,#e6ebef 2px 5px)"></span>Gap: no readings, temperature unknown</li>
			<li><span class="swatch" style="background:#8a4a06"></span>Door open</li>
			<li><span class="swatch" style="background:#a12c2c"></span>Above range</li>
			<li><span class="swatch" style="background:#1f4e9c"></span>Below range</li>
		</ul>
		{#if model.empty}No readings were received for this shipment by the time the case was opened.{/if}
		Times are UTC. Gaps and episodes come from the stored rule evaluation in the snapshot.
	</figcaption>
</figure>

<details class="card">
	<summary>Table of all {rows.length} readings ({outside} outside the range)</summary>
	<div class="table-wrap">
		<table>
			<caption class="visually-hidden">Readings in the case snapshot, oldest first</caption>
			<thead>
				<tr>
					<th scope="col">Measured (UTC)</th>
					<th scope="col">Sensor</th>
					<th scope="col">Seq</th>
					<th scope="col">Temperature</th>
					<th scope="col">Against limits</th>
					<th scope="col">Door</th>
				</tr>
			</thead>
			<tbody>
				{#each rows as r (r.serial + r.seq + r.at)}
					<tr>
						<td>{formatUtcSeconds(r.at)}</td>
						<td><code>{r.serial}</code></td>
						<td>{r.seq}</td>
						<td>{r.temp}</td>
						<td class="range-{r.range}">{rangeLabels[r.range]}</td>
						<td>{r.door}</td>
					</tr>
				{/each}
			</tbody>
		</table>
	</div>
</details>

<style>
	.chart {
		margin: 0 0 1rem;
		background: var(--ct-surface);
		border: 1px solid var(--ct-border);
		border-radius: 0.5rem;
		padding: 0.75rem;
	}
	svg[role='img'] {
		width: 100%;
		height: auto;
	}
	.grid {
		stroke: var(--ct-border);
	}
	.limit {
		stroke: var(--ct-alert);
		stroke-dasharray: 4 4;
	}
	.tick {
		font-size: 11px;
		fill: var(--ct-muted);
	}
	figcaption {
		color: var(--ct-muted);
		font-size: 0.875rem;
	}
</style>
