// SPDX-License-Identifier: EUPL-1.2

// The browser script of the web interface, run as the pages load it: once, on a document whose forms, dialog and
// toasts each test writes. Tabler's modal is replaced by a stand-in that only shows and hides the dialog.
import { afterEach, beforeEach, test } from 'node:test';
import assert from 'node:assert/strict';
import { createRequire } from 'node:module';
import { JSDOM, VirtualConsole } from 'jsdom';

const errors = [];
const virtualConsole = new VirtualConsole();
virtualConsole.on('jsdomError', (error) => errors.push(error));
const { window } = new JSDOM('<!DOCTYPE html><body></body>', { url: 'https://alvenia.test/', virtualConsole });
globalThis.window = window;
globalThis.document = window.document;
window.tabler = {
	Modal: {
		getOrCreateInstance: (element) => ({
			show: () => element.classList.add('show'),
			hide: () => element.classList.remove('show'),
		}),
	},
};
createRequire(import.meta.url)('../../internal/web/static/alvenia.js');

// What the browser would send: a submit no handler cancelled, recorded after the script's own handler.
const sent = [];
document.addEventListener('submit', (event) => {
	if (!event.defaultPrevented) {
		sent.push(event);
	}
	event.preventDefault();
});

const dialog = `
<div class="modal" id="confirm-dialog">
	<div id="confirm-text"></div>
	<button type="button" id="confirm-accept">Confirm</button>
</div>`;

const deletion = `
<form method="post" action="/admin/repositories/x/delete" data-confirm="Delete the repository x?">
	<button type="submit" name="go" value="yes">Delete x</button>
</form>`;

beforeEach(() => {
	sent.length = 0;
	errors.length = 0;
	document.body.innerHTML = '';
});

afterEach(() => {
	assert.deepEqual(errors, [], 'the script raised an error');
});

function page(html) {
	document.body.innerHTML = html;
	return {
		modal: document.getElementById('confirm-dialog'),
		accept: document.getElementById('confirm-accept'),
		button: document.querySelector('form button'),
	};
}

test('a destructive form asks in the dialog, then sends once, by the button that sent it', () => {
	const { modal, accept, button } = page(dialog + deletion);
	button.click();
	assert.equal(sent.length, 0, 'sent before any confirmation');
	assert.ok(modal.classList.contains('show'));
	assert.equal(document.getElementById('confirm-text').textContent, 'Delete the repository x?');
	assert.equal(accept.textContent, 'Delete x');

	accept.click();
	accept.click();
	assert.equal(sent.length, 1, 'a double click sent the action twice');
	assert.equal(sent[0].submitter, button);
	assert.ok(!modal.classList.contains('show'));
});

test('a dialog left without accepting sends nothing, and the next submit asks again', () => {
	const { modal, button } = page(dialog + deletion);
	button.click();
	modal.classList.remove('show');
	button.click();
	assert.equal(sent.length, 0);
	assert.ok(modal.classList.contains('show'));
});

test('a send that fails leaves the form asking again', () => {
	const { modal, accept, button } = page(dialog + deletion);
	const form = button.form;
	button.click();
	// The button left the form meanwhile, so sending by it throws.
	button.remove();
	accept.click();
	assert.equal(errors.length, 1, 'the failed send did not throw');
	errors.length = 0;
	form.append(button);
	button.click();
	assert.equal(sent.length, 0, 'the failed send kept the form confirmed');
	assert.ok(modal.classList.contains('show'));
});

test('a form without data-confirm is sent at once', () => {
	const { button } = page(dialog + '<form method="post" action="/x"><button type="submit">Save</button></form>');
	button.click();
	assert.equal(sent.length, 1);
});

function toast(delay) {
	return `<output class="toast show" data-autohide="${delay}"><span class="toast-body">Done.<button type="button" class="btn-close"></button></span><span class="toast-progress"></span></output>`;
}

test('a toast of the page leaves after the delay it carries, its bar emptying over that delay', (t) => {
	t.mock.timers.enable({ apis: ['setTimeout'] });
	document.body.innerHTML = toast(5000) + toast(30000);
	document.dispatchEvent(new window.Event('DOMContentLoaded'));
	const [success, failure] = document.querySelectorAll('.toast');
	assert.equal(success.querySelector('.toast-progress').style.animationDuration, '5000ms');
	assert.equal(failure.querySelector('.toast-progress').style.animationDuration, '30000ms');

	t.mock.timers.tick(4999);
	assert.ok(success.isConnected);
	t.mock.timers.tick(1);
	assert.ok(!success.isConnected, 'the success stayed past 5 seconds');
	assert.ok(failure.isConnected, 'the error left with the success');
	t.mock.timers.tick(25000);
	assert.ok(!failure.isConnected, 'the error stayed past 30 seconds');
});

test('a toast of a live update leaves after its delay too, whether it is the swapped element or inside it', (t) => {
	t.mock.timers.enable({ apis: ['setTimeout'] });
	document.body.innerHTML = `<div id="live-toast">${toast(5000)}</div>${toast(5000)}`;
	const [inside, alone] = document.querySelectorAll('.toast');
	document.getElementById('live-toast').dispatchEvent(new window.CustomEvent('htmx:oobAfterSwap', { bubbles: true }));
	alone.dispatchEvent(new window.CustomEvent('htmx:oobAfterSwap', { bubbles: true }));
	t.mock.timers.tick(5000);
	assert.ok(!inside.isConnected);
	assert.ok(!alone.isConnected);
});

test('a click on a toast or on its cross takes it away at once', () => {
	document.body.innerHTML = toast(5000) + toast(30000);
	const [first, second] = document.querySelectorAll('.toast');
	first.querySelector('.btn-close').click();
	second.querySelector('.toast-body').click();
	assert.ok(!first.isConnected);
	assert.ok(!second.isConnected);
});
