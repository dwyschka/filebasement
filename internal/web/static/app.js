// Filebasement — the small amount of client behaviour the UI needs.
// No framework: theme, sidebar, dialogs, confirmations, copy and live run logs.
(function () {
    'use strict';

    function store(key, value) {
        try {
            if (value === undefined) return localStorage.getItem(key);
            localStorage.setItem(key, value);
        } catch (e) {
            /* private mode */
        }
        return null;
    }

    // --- theme ------------------------------------------------------------
    function currentTheme() {
        return document.documentElement.getAttribute('data-theme') || 'dark';
    }

    function applyTheme(theme) {
        document.documentElement.setAttribute('data-theme', theme);
        store('theme', theme);
        document.querySelectorAll('[data-theme-label]').forEach(function (el) {
            el.textContent = theme === 'dark' ? 'Dark' : 'Light';
        });
    }

    // The inline <script> in <head> already applied the stored theme; keep the
    // toggle label in sync.
    applyTheme(currentTheme());

    document.addEventListener('click', function (event) {
        var toggle = event.target.closest('[data-toggle-theme]');
        if (toggle) {
            event.preventDefault();
            applyTheme(currentTheme() === 'dark' ? 'light' : 'dark');
            return;
        }

        var collapse = event.target.closest('[data-toggle-sidebar]');
        if (collapse) {
            event.preventDefault();
            var root = document.documentElement;
            var next = root.getAttribute('data-sidebar') === 'collapsed' ? 'expanded' : 'collapsed';
            root.setAttribute('data-sidebar', next);
            store('sidebar', next);
            return;
        }

        var drawer = event.target.closest('[data-toggle-drawer]');
        if (drawer) {
            event.preventDefault();
            var open = document.documentElement.getAttribute('data-drawer') === 'open';
            document.documentElement.setAttribute('data-drawer', open ? 'closed' : 'open');
            return;
        }

        var opener = event.target.closest('[data-open-modal]');
        if (opener) {
            event.preventDefault();
            var modal = document.getElementById(opener.getAttribute('data-open-modal'));
            if (modal) {
                fillModal(modal, opener);
                modal.showModal();
            }
            return;
        }

        var closer = event.target.closest('[data-close-modal]');
        if (closer) {
            event.preventDefault();
            var parent = closer.closest('dialog');
            if (parent) parent.close();
            return;
        }

        var copy = event.target.closest('[data-copy]');
        if (copy) {
            event.preventDefault();
            var text = copy.getAttribute('data-copy');
            if (!text) {
                var source = copy.getAttribute('data-copy-target');
                var input = source ? document.querySelector(source) : null;
                text = input ? input.value : '';
            }
            navigator.clipboard.writeText(text).then(function () {
                var original = copy.getAttribute('data-copy-label') || copy.textContent;
                copy.textContent = 'Copied';
                setTimeout(function () {
                    copy.textContent = original;
                }, 1400);
            });
            return;
        }

        // Close open <details> dropdowns when clicking elsewhere.
        document.querySelectorAll('details.dropdown[open]').forEach(function (details) {
            if (!details.contains(event.target)) details.removeAttribute('open');
        });
    });

    // A modal opened by a row action can be pre-filled from data attributes:
    // data-field-<name>="value" fills any [data-modal-field="<name>"].
    function fillModal(modal, opener) {
        Array.prototype.forEach.call(opener.attributes, function (attr) {
            if (attr.name.indexOf('data-field-') !== 0) return;
            var name = attr.name.slice('data-field-'.length);
            var target = modal.querySelector('[data-modal-field="' + name + '"]');
            if (!target) return;
            if (target.tagName === 'INPUT' || target.tagName === 'TEXTAREA' || target.tagName === 'SELECT') {
                target.value = attr.value;
            } else {
                target.textContent = attr.value;
            }
        });
        var template = opener.getAttribute('data-template');
        var templateTarget = modal.querySelector('[data-modal-template]');
        if (template && templateTarget) templateTarget.textContent = template;
    }

    // --- destructive confirmations ---------------------------------------
    document.addEventListener('submit', function (event) {
        var form = event.target;
        var message = form.getAttribute('data-confirm');
        if (message && !window.confirm(message)) {
            event.preventDefault();
        }
    });

    // --- toasts -----------------------------------------------------------
    function dismiss(toast) {
        toast.style.transition = 'opacity 160ms ease, transform 160ms ease';
        toast.style.opacity = '0';
        toast.style.transform = 'translateY(6px)';
        setTimeout(function () {
            toast.remove();
        }, 180);
    }

    document.querySelectorAll('.toast').forEach(function (toast) {
        var timeout = parseInt(toast.getAttribute('data-timeout') || '6000', 10);
        if (timeout > 0) setTimeout(function () { dismiss(toast); }, timeout);
    });

    document.addEventListener('click', function (event) {
        var close = event.target.closest('.toast .close');
        if (close) dismiss(close.closest('.toast'));
    });

    // --- filter forms -----------------------------------------------------
    document.querySelectorAll('[data-auto-submit]').forEach(function (el) {
        el.addEventListener('change', function () {
            var form = el.closest('form');
            if (form) form.requestSubmit();
        });
    });

    // --- live run status --------------------------------------------------
    var poller = document.querySelector('[data-poll-url]');
    if (poller) {
        var url = poller.getAttribute('data-poll-url');
        var log = document.querySelector('[data-run-log]');
        var tick = function () {
            fetch(url, { headers: { Accept: 'application/json' }, credentials: 'same-origin' })
                .then(function (res) { return res.ok ? res.json() : null; })
                .then(function (data) {
                    if (!data) return;
                    var badge = document.querySelector('[data-run-status]');
                    if (badge) {
                        badge.textContent = data.status_label;
                        badge.className = 'badge ' + data.status_class;
                        if (data.status === 'running' || data.status === 'queued') {
                            badge.innerHTML = '<i class="dot pulse"></i>' + data.status_label;
                        }
                    }
                    var meta = document.querySelector('[data-run-meta]');
                    if (meta) meta.textContent = data.meta;
                    if (log && data.log) {
                        var atBottom = log.scrollHeight - log.scrollTop - log.clientHeight < 40;
                        log.textContent = data.log;
                        if (atBottom) log.scrollTop = log.scrollHeight;
                    }
                    if (data.status === 'running' || data.status === 'queued') {
                        setTimeout(tick, 3000);
                    } else if (data.reload) {
                        setTimeout(function () { window.location.reload(); }, 900);
                    }
                })
                .catch(function () {
                    setTimeout(tick, 6000);
                });
        };
        setTimeout(tick, 2500);
    }
})();
