// SPDX-License-Identifier: EUPL-1.2

// The label each copy button had before any click, so a click during a message never keeps the message.
const copyLabels = new WeakMap();

// The texts come translated with the page, on its body.
const texts = document.body.dataset;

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
		flash(button, texts.copyFailed);
		return;
	}
	navigator.clipboard.writeText(text).then(
			() => flash(button, texts.copied),
			() => flash(button, texts.copyFailed),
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

// A form marked [data-confirm] asks before an action that cannot be undone, in the dialog of the layout, whose
// button takes the label of the form's own.
const confirmed = new WeakSet();
document.addEventListener('submit', (event) => {
	const form = event.target;
	const question = form.dataset.confirm;
	if (!question || confirmed.has(form)) {
		return;
	}
	event.preventDefault();
	// The button that sent the form sends it again, with its own name and value if it has some. The mark only
	// lasts the synchronous submit, so a send that throws or is cancelled asks again next time.
	const submitter = event.submitter;
	const send = () => {
		confirmed.add(form);
		try {
			form.requestSubmit(submitter);
		} finally {
			confirmed.delete(form);
		}
	};
	const dialog = document.getElementById('confirm-dialog');
	dialog.querySelector('#confirm-text').textContent = question;
	const accept = dialog.querySelector('#confirm-accept');
	accept.textContent = submitter?.textContent.trim() || texts.confirm;
	const modal = window.tabler.Modal.getOrCreateInstance(dialog);
	// Once only: a double click during the closing animation must not send the action twice.
	accept.onclick = () => {
		accept.onclick = null;
		modal.hide();
		send();
	};
	modal.show();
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

// A toast leaves by itself after the delay the server gave it, its bar emptying meanwhile, whether it came with the
// page or with a live update.
function autohide(root) {
	const selector = '.toast[data-autohide]';
	const toasts = [...root.querySelectorAll(selector)];
	if (root.matches?.(selector)) {
		toasts.push(root);
	}
	for (const toast of toasts) {
		const delay = Number(toast.dataset.autohide);
		const bar = toast.querySelector('.toast-progress');
		if (bar) {
			bar.style.animationDuration = delay + 'ms';
		}
		setTimeout(() => toast.remove(), delay);
	}
}

// A click on a toast, its cross included, takes it away at once.
document.addEventListener('click', (event) => {
	event.target.closest('.toast[data-autohide]')?.remove();
});

document.addEventListener('DOMContentLoaded', () => autohide(document));
document.addEventListener('htmx:oobAfterSwap', (event) => autohide(event.target));
