<script lang="ts">
	import { enhance } from '$app/forms';
	import { issuePlace, issueText, segments, statusLabel, type Draft, type Facts } from './drafts.ts';
	import { formatUtc } from './shipments.ts';

	let {
		facts,
		drafts,
		aiEnabled,
		canRequest,
		canReview,
		orgSlug,
		message = null,
		requestId = null
	}: {
		facts: Facts | null;
		drafts: Draft[] | null;
		aiEnabled: boolean;
		canRequest: boolean;
		canReview: boolean;
		orgSlug: string;
		message?: string | null;
		requestId?: string | null;
	} = $props();

	const known = $derived(new Set((facts?.facts ?? []).map((f) => f.id)));
	const factText = $derived(new Map((facts?.facts ?? []).map((f) => [f.id, f.text])));
	let selected = $state<string | null>(null);
	const highlighted = $derived(new Set(selected ? [selected] : []));
	let busy = $state(false);

	function cites(d: Draft): Set<string> {
		return new Set(d.factRefs);
	}
</script>

<section class="card ai-panel" aria-labelledby="ai-drafts">
	<h2 id="ai-drafts">Incident summary drafts <span class="ai-label">AI-generated</span></h2>
	<p class="ai-note">
		Drafts are written by a model from the computed facts below, never from raw readings or notes. Every number, time and fact ID is checked
		against the facts before a draft is shown; drafts that fail are rejected. A draft is not a decision about the product.
	</p>

	{#if message}
		<p class="not-verified" role="alert">{message}{#if requestId}<small> (request {requestId})</small>{/if}</p>
	{/if}

	{#if canRequest}
		{#if aiEnabled}
			<form
				method="POST"
				action="?/draft"
				use:enhance={() => {
					busy = true;
					return async ({ update }) => {
						await update();
						busy = false;
					};
				}}
			>
				<input type="hidden" name="org" value={orgSlug} />
				<button type="submit" disabled={busy || !facts}>{busy ? 'Drafting…' : 'Draft a summary'}</button>
			</form>
		{:else}
			<p>AI drafting is turned off; write the summary by hand.</p>
		{/if}
	{/if}

	{#if drafts === null}
		<p>The drafts could not be loaded.</p>
	{:else if drafts.length === 0}
		<p>No drafts yet.</p>
	{:else}
		{#each drafts as d (d.id)}
			<article class="draft draft-{d.status}" aria-label="Draft from {formatUtc(d.createdAt)}">
				<header>
					<span class="ai-label">AI-generated</span>
					<strong>{statusLabel[d.status]}</strong>
					<small>
						{formatUtc(d.createdAt)} · requested by {d.createdByName} · {d.provider} model <code>{d.model}</code>, prompt
						<code>{d.promptVersion}</code>, {d.usage.promptTokens + d.usage.completionTokens} tokens, {d.usage.latencyMs} ms
						{#if d.decidedAt}· {d.status} by {d.decidedByName ?? 'a reviewer'} at {formatUtc(d.decidedAt)}{/if}
					</small>
				</header>

				{#if d.status === 'rejected'}
					<p>The fact check rejected this draft, so its text is not shown. Write the summary by hand.</p>
					<ul>
						{#each d.issues as is (is.code + is.path)}
							<li>In the {issuePlace(is.path)}: {issueText(is.code)}.</li>
						{/each}
					</ul>
				{:else if d.content}
					{@const c = d.content}
					<p class="draft-summary">
						{#each segments(c.summary, known) as s, i (i)}
							{#if s.factId}
								<a class="fact-ref" href="#fact-{s.factId}" onmouseenter={() => (selected = s.factId)} onfocus={() => (selected = s.factId)}
									>{s.text}</a
								>
							{:else}{s.text}{/if}
						{/each}
					</p>
					{#if c.timeline.length > 0}
						<h3>Timeline</h3>
						<ol class="draft-timeline">
							{#each c.timeline as entry, i (i)}
								<li>
									<a class="fact-ref" href="#fact-{entry.factId}" onmouseenter={() => (selected = entry.factId)}
										onfocus={() => (selected = entry.factId)}>{entry.factId}</a
									>
									{entry.text}
									<div class="fact-source"><small>Fact: {factText.get(entry.factId) ?? 'not in the current facts'}</small></div>
								</li>
							{/each}
						</ol>
					{/if}
					{#if c.openQuestions.length > 0}
						<h3>Open questions</h3>
						<ul>{#each c.openQuestions as q, i (i)}<li>{q}</li>{/each}</ul>
					{/if}
					{#if c.limitations.length > 0}
						<h3>Limitations</h3>
						<ul>{#each c.limitations as l, i (i)}<li>{l}</li>{/each}</ul>
					{/if}
					{#if facts && d.envelopeSha256 !== facts.sha256}
						<p><small>Drafted from an earlier version of the facts.</small></p>
					{/if}
					{#if canReview && d.status === 'draft'}
						<form method="POST" action="?/decide" use:enhance class="draft-actions">
							<input type="hidden" name="org" value={orgSlug} />
							<input type="hidden" name="draftId" value={d.id} />
							<button type="submit" name="decision" value="accept">Accept draft</button>
							<button type="submit" name="decision" value="dismiss">Dismiss</button>
						</form>
					{/if}
				{/if}
				<p class="visually-hidden">Cites {[...cites(d)].join(', ') || 'no facts'}.</p>
			</article>
		{/each}
	{/if}

	{#if facts}
		<details open={selected !== null}>
			<summary>Facts the drafts were checked against ({facts.facts.length})</summary>
			<ol class="fact-list">
				{#each facts.facts as f (f.id)}
					<li id="fact-{f.id}" class:highlight={highlighted.has(f.id)}><code>{f.id}</code> {f.text}</li>
				{/each}
			</ol>
			<p><small>Facts SHA-256 <code class="hash">{facts.sha256}</code></small></p>
		</details>
	{:else}
		<p>No facts are available for this case (the snapshot is not verified).</p>
	{/if}
</section>

<style>
	.ai-label {
		display: inline-block;
		padding: 0 0.4rem;
		border: 1px solid currentColor;
		border-radius: 0.25rem;
		font-size: 0.75rem;
		font-weight: 600;
		text-transform: uppercase;
		vertical-align: middle;
	}
	.draft {
		border-top: 1px solid #ccc;
		padding-top: 0.75rem;
		margin-top: 0.75rem;
	}
	.draft header {
		display: flex;
		flex-wrap: wrap;
		gap: 0.5rem;
		align-items: baseline;
	}
	.draft-rejected,
	.draft-dismissed {
		opacity: 0.85;
	}
	.draft-summary {
		white-space: pre-line;
	}
	.fact-ref {
		font-family: monospace;
		font-size: 0.85em;
		padding: 0 0.2rem;
		background: #eef3ff;
		border-radius: 0.2rem;
	}
	.fact-source {
		color: #444;
	}
	.fact-list li.highlight {
		background: #fff4c2;
		outline: 2px solid #e0b400;
	}
	.draft-actions {
		display: flex;
		gap: 0.5rem;
	}
</style>
