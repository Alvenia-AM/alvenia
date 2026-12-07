// SPDX-License-Identifier: EUPL-1.2

// The label each copy button had before any click, so a click during a message never keeps the message.
const copyLabels = new WeakMap();

const copyFailed = 'Copy failed, select the text';

// Shows message on the button for a moment, then its own label again; screen readers hear it from #copy-status.
function flash(button, message) {
	if (!copyLabels.has(button)) {
		copyLabels.set(button, button.innerHTML);
	}
	button.textContent = message;
	document.getElementById('copy-status').textContent = message;
	clearTimeout(button.copyTimer);
	button.copyTimer = setTimeout(() => {
		button.innerHTML = copyLabels.get(button);
	}, 2000);
}

// A [data-copy] button copies its value, or else the snippet of its block, and says so for a moment.
function copy(button) {
	const text = button.dataset.copy || button.closest('.snippet-block').querySelector('pre').textContent;
	// The clipboard API only exists on HTTPS pages and localhost.
	if (!navigator.clipboard) {
		flash(button, copyFailed);
		return;
	}
	navigator.clipboard.writeText(text).then(
			() => flash(button, 'Copied'),
			() => flash(button, copyFailed),
	);
}

// The theme script of Tabler reads the choice back from this key on the next page.
function setTheme(theme) {
	try {
		localStorage.setItem('tabler-theme', theme);
	} catch {
		// Private browsing: the choice lasts for this page only.
	}
	document.documentElement.dataset.bsTheme = theme;
}

document.addEventListener('click', (event) => {
	const copyButton = event.target.closest('[data-copy]');
	if (copyButton) {
		copy(copyButton);
		return;
	}
	const themeButton = event.target.closest('[data-theme-set]');
	if (themeButton) {
		setTheme(themeButton.dataset.themeSet);
	}
});

// A form marked [data-confirm] asks before an action that cannot be undone.
document.addEventListener('submit', (event) => {
	const question = event.target.dataset.confirm;
	if (question && !window.confirm(question)) {
		event.preventDefault();
	}
});

// "/" goes to the search, as on most code hosts, unless the user is typing.
document.addEventListener('keydown', (event) => {
	const target = event.target;
	if (event.key !== '/' || event.ctrlKey || event.metaKey || event.altKey
			|| target.isContentEditable || ['INPUT', 'SELECT', 'TEXTAREA'].includes(target.tagName)) {
		return;
	}
	event.preventDefault();
	const field = document.getElementById('search-q');
	if (field) {
		field.focus();
		field.select();
	} else {
		window.location.href = '/search';
	}
});

// A toast fades out by itself, whether it came with the page or with a live update.
function autohide(root) {
	const selector = '.toast[data-autohide]';
	const toasts = [...root.querySelectorAll(selector)];
	if (root.matches?.(selector)) {
		toasts.push(root);
	}
	for (const toast of toasts) {
		setTimeout(() => {
			toast.classList.remove('show');
		}, 4000);
	}
}

document.addEventListener('DOMContentLoaded', () => autohide(document));
document.addEventListener('htmx:oobAfterSwap', (event) => autohide(event.target));
