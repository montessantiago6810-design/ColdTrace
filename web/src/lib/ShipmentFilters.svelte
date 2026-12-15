<script lang="ts">
	import { enhance } from '$app/forms';
	import {
		alertKinds,
		alertLabels,
		chipsFor,
		fieldLabels,
		fieldProblem,
		filterFields,
		maxFilterText,
		modeLabels,
		modes,
		type Filter,
		type FilterField,
		type FilterSuggestion
	} from './filters.ts';
	import { shipmentStatuses, statusLabels } from './shipments.ts';

	interface Props {
		org: { slug: string; name: string };
		orgs: { slug: string; name: string }[];
		/** The filter the list was loaded with. */
		current: Filter;
		dropped: FilterField[];
		/** The last describe action's result. */
		form: { text?: string; suggestion?: FilterSuggestion; message?: string; requestId?: string } | null;
	}

	let { org, orgs, current, dropped, form }: Props = $props();

	// The draft starts from the AI suggestion when there is one, else from the
	// URL. Chips and inputs edit the same draft; nothing runs until "Show".
	const initial = (): Filter => ({ ...(form?.suggestion?.filter ?? current) });
	let draft = $state<Filter>(initial());
	const fromSuggestion = $derived(Boolean(form?.suggestion));
	let pending = $state(false);
	$effect(() => {
		draft = initial();
	});

	const chips = $derived(chipsFor(draft));
	const problems = $derived(Object.fromEntries(filterFields.map((k) => [k, fieldProblem(k, draft[k], draft)])) as Record<FilterField, string>);
	const invalid = $derived(filterFields.some((k) => problems[k] !== ''));

	function remove(field: FilterField) {
		draft[field] = '';
	}
	function clearAll() {
		for (const k of filterFields) draft[k] = '';
	}
</script>

<section class="filters" aria-labelledby="filters-title">
	<h2 id="filters-title" class="visually-hidden">Filters</h2>

	<form
		method="POST"
		action="?/describe"
		class="describe"
		use:enhance={() => {
			pending = true;
			return async ({ update }) => {
				await update({ reset: false });
				pending = false;
			};
		}}
	>
		<input type="hidden" name="org" value={org.slug} />
		<label for="describe-text">Describe the shipments</label>
		<div class="describe-row">
			<input
				id="describe-text"
				name="text"
				type="text"
				maxlength={maxFilterText}
				value={form?.text ?? ''}
				placeholder="Reefer shipments to Site B yesterday with gaps"
				aria-describedby="describe-help"
			/>
			<button type="submit" disabled={pending}>{pending ? 'Suggesting…' : 'Suggest filters'}</button>
		</div>
		<small id="describe-help">An AI model turns the text into the filters below. Check them before you run the list.</small>
		{#if form?.message}
			<p class="field-error" role="alert">{form.message}{#if form.requestId}<small> (request {form.requestId})</small>{/if}</p>
		{/if}
	</form>

	{#if dropped.length > 0}
		<p class="notice" role="status">
			Ignored invalid filters from the link: {dropped.map((d) => fieldLabels[d]).join(', ')}.
		</p>
	{/if}

	<form method="GET" class="filter-form">
		{#if fromSuggestion && form?.suggestion}
			<p class="suggestion-note" role="status">
				<span class="ai-label">AI suggestion</span>
				Not applied yet — edit or remove filters, then choose Show.
				<small>({form.suggestion.provider} · {form.suggestion.model} · {form.suggestion.promptVersion}; relative dates from {form.suggestion.today} UTC)</small>
			</p>
			{#if form.suggestion.unparsed.length > 0}
				<p class="unparsed">Not understood: {form.suggestion.unparsed.map((u) => `“${u}”`).join(', ')}</p>
			{/if}
		{/if}

		<ul class="chips" aria-label="Active filters">
			{#each chips as c (c.field)}
				<li class="filter-chip" class:invalid={problems[c.field] !== ''}>
					<span>{c.label}: <strong>{c.value}</strong></span>
					<button type="button" class="chip-remove" onclick={() => remove(c.field)} aria-label="Remove filter {c.label}">×</button>
				</li>
			{:else}
				<li class="no-chips">No filters — all shipments, newest first.</li>
			{/each}
		</ul>

		{#if orgs.length > 1}
			<label>
				Organization
				<select name="org" value={org.slug}>
					{#each orgs as o (o.slug)}
						<option value={o.slug}>{o.name}</option>
					{/each}
				</select>
			</label>
		{:else}
			<input type="hidden" name="org" value={org.slug} />
		{/if}

		<div class="filter-grid">
			<label>
				{fieldLabels.status}
				<select name="status" bind:value={draft.status}>
					<option value="">Any</option>
					{#each shipmentStatuses as s (s)}
						<option value={s}>{statusLabels[s]}</option>
					{/each}
				</select>
			</label>
			<label>
				{fieldLabels.mode}
				<select name="mode" bind:value={draft.mode}>
					<option value="">Any</option>
					{#each modes as m (m)}
						<option value={m}>{modeLabels[m]}</option>
					{/each}
				</select>
			</label>
			<label>
				{fieldLabels.origin}
				<input name="origin" type="text" maxlength="120" bind:value={draft.origin} aria-invalid={problems.origin !== ''} />
				{#if problems.origin}<span class="field-error">{problems.origin}</span>{/if}
			</label>
			<label>
				{fieldLabels.destination}
				<input name="destination" type="text" maxlength="120" bind:value={draft.destination} aria-invalid={problems.destination !== ''} />
				{#if problems.destination}<span class="field-error">{problems.destination}</span>{/if}
			</label>
			<label>
				{fieldLabels.plannedFrom} (UTC)
				<input name="plannedFrom" type="date" bind:value={draft.plannedFrom} aria-invalid={problems.plannedFrom !== ''} />
				{#if problems.plannedFrom}<span class="field-error">{problems.plannedFrom}</span>{/if}
			</label>
			<label>
				{fieldLabels.plannedTo} (UTC)
				<input name="plannedTo" type="date" bind:value={draft.plannedTo} aria-invalid={problems.plannedTo !== ''} />
				{#if problems.plannedTo}<span class="field-error">{problems.plannedTo}</span>{/if}
			</label>
			<label>
				{fieldLabels.alert}
				<select name="alert" bind:value={draft.alert}>
					<option value="">No condition</option>
					{#each alertKinds as k (k)}
						<option value={k}>{alertLabels[k]}</option>
					{/each}
				</select>
			</label>
		</div>
		<div class="filter-actions">
			<button type="submit" disabled={invalid}>Show</button>
			<button type="button" class="secondary" onclick={clearAll}>Clear filters</button>
		</div>
	</form>
</section>

<style>
	.filters {
		margin-bottom: 1rem;
	}
	.describe-row {
		display: flex;
		gap: 0.5rem;
	}
	.describe-row input {
		flex: 1;
		min-width: 0;
	}
	.filter-form {
		margin-top: 0.75rem;
	}
	.filter-grid {
		display: grid;
		grid-template-columns: repeat(auto-fit, minmax(12rem, 1fr));
		gap: 0.5rem 1rem;
	}
	.filter-actions {
		display: flex;
		gap: 0.5rem;
		margin-top: 0.5rem;
	}
	.chips {
		display: flex;
		flex-wrap: wrap;
		gap: 0.4rem;
		list-style: none;
		padding: 0;
		margin: 0.5rem 0;
	}
	.filter-chip {
		display: inline-flex;
		align-items: center;
		gap: 0.25rem;
		padding: 0.1rem 0.25rem 0.1rem 0.6rem;
		border: 1px solid var(--ct-brand, #1d4ed8);
		border-radius: 1rem;
		font-size: 0.875rem;
	}
	.filter-chip.invalid {
		border-color: var(--ct-alert, #b91c1c);
	}
	.chip-remove {
		border: none;
		background: none;
		padding: 0 0.35rem;
		font-size: 1rem;
		line-height: 1;
		cursor: pointer;
	}
	.no-chips {
		color: var(--ct-muted, #555);
	}
	.ai-label {
		display: inline-block;
		padding: 0 0.4rem;
		border: 1px solid currentColor;
		border-radius: 0.25rem;
		font-size: 0.75rem;
		font-weight: 600;
		text-transform: uppercase;
	}
	.unparsed {
		color: var(--ct-muted, #555);
	}
</style>
