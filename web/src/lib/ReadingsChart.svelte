<script lang="ts">
	import { buildChart } from './chart.ts';
	import { formatTemp, formatUtc, resolutionLabels, summarize, type ShipmentReadings } from './shipments.ts';

	let { readings }: { readings: ShipmentReadings } = $props();

	const model = $derived(buildChart(readings));
	const summary = $derived(summarize(readings));
	// Distinguishable without colour alone: each device also gets a dash pattern.
	const strokes = ['#0b4f6c', '#7a4b00', '#5b2a86', '#1d6b3a'];
	const dashes = ['', '6 3', '2 3', '10 3 2 3'];
	const unit = $derived(readings.resolution === 'raw' ? 'readings' : 'buckets');
</script>

<figure class="chart">
	<svg viewBox="0 0 {model.box.width} {model.box.height}" role="img" aria-labelledby="chart-title chart-desc">
		<title id="chart-title">Temperature, {formatUtc(readings.from)} to {formatUtc(readings.to)}</title>
		<desc id="chart-desc">
			{resolutionLabels[readings.resolution]}. Dashed red lines mark the profile limits {formatTemp(readings.limits.minCMilli)} and
			{formatTemp(readings.limits.maxCMilli)}. The table below lists the same data per sensor.
		</desc>
		{#each model.yTicks as t (t.pos)}
			<line class="grid" x1={model.box.left} x2={model.box.width - model.box.right} y1={t.pos} y2={t.pos} />
			<text class="tick" x={model.box.left - 6} y={t.pos + 4} text-anchor="end">{t.label}</text>
		{/each}
		{#each model.xTicks as t (t.pos)}
			<text class="tick" x={t.pos} y={model.box.height - 8} text-anchor="middle">{t.label}</text>
		{/each}
		<line class="limit" x1={model.box.left} x2={model.box.width - model.box.right} y1={model.maxLimitY} y2={model.maxLimitY} />
		<line class="limit" x1={model.box.left} x2={model.box.width - model.box.right} y1={model.minLimitY} y2={model.minLimitY} />
		{#each model.series as s, i (s.serial)}
			{#if s.band}<path d={s.band} fill={strokes[i % strokes.length]} fill-opacity="0.15" stroke="none" />{/if}
			<path d={s.line} fill="none" stroke={strokes[i % strokes.length]} stroke-width="1.5" stroke-dasharray={dashes[i % dashes.length]} />
		{/each}
		<text class="tick" x={model.box.left - 6} y={model.box.top - 2} text-anchor="end">°C</text>
	</svg>
	<figcaption>
		{#if model.empty}
			No readings from assigned sensors in this window.
		{:else}
			{resolutionLabels[readings.resolution]}{readings.resolution === 'raw' ? '' : ': line = average, band = min–max'}. Gaps longer than
			{readings.resolution === '15m' ? '45' : '5'} minutes are left open.
		{/if}
		{#if readings.truncated}<strong>Only the first 10,000 readings are shown; choose a bucket resolution for the whole window.</strong>{/if}
	</figcaption>
</figure>

{#if summary.length > 0}
	<div class="table-wrap">
		<table>
			<caption class="visually-hidden">Readings per sensor</caption>
			<thead>
				<tr>
					<th scope="col">Sensor</th>
					<th scope="col">Readings</th>
					<th scope="col">Lowest</th>
					<th scope="col">Highest</th>
					<th scope="col">{unit} outside limits</th>
				</tr>
			</thead>
			<tbody>
				{#each summary as s, i (s.serial)}
					<tr>
						<th scope="row">
							<svg width="24" height="8" aria-hidden="true"><line x1="0" x2="24" y1="4" y2="4" stroke={strokes[i % strokes.length]} stroke-width="2" stroke-dasharray={dashes[i % dashes.length]} /></svg>
							<code>{s.serial}</code> {s.name}
						</th>
						<td>{s.readings}</td>
						<td>{s.min === null ? '—' : formatTemp(s.min)}</td>
						<td>{s.max === null ? '—' : formatTemp(s.max)}</td>
						<td class:status-down={s.outside > 0}>{s.outside}</td>
					</tr>
				{/each}
			</tbody>
		</table>
	</div>
{/if}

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
