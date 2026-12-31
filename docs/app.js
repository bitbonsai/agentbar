(function () {
  var root = document.documentElement;
  var themes = ['system', 'mocha', 'latte'];
  var themeButtons = Array.prototype.slice.call(document.querySelectorAll('[data-theme-set]'));

  function applyTheme(t) {
    if (themes.indexOf(t) === -1) t = 'system';
    root.dataset.theme = t;
    try { localStorage.setItem('agentbar.theme', t); } catch (e) {}
    themeButtons.forEach(function (btn) {
      btn.setAttribute('aria-pressed', btn.dataset.themeSet === t ? 'true' : 'false');
    });
  }

  applyTheme(root.dataset.theme || 'system');

  themeButtons.forEach(function (btn) {
    btn.addEventListener('click', function () {
      applyTheme(btn.dataset.themeSet);
    });
  });

  // Live macOS menu bar clock
  var clockEl = document.getElementById('menubarClock');
  function updateClock() {
    if (!clockEl) return;
    var now = new Date();
    var day = now.toLocaleDateString(undefined, { weekday: 'short' });
    var time = now.toLocaleTimeString(undefined, { hour: '2-digit', minute: '2-digit', hour12: false });
    clockEl.textContent = day + ' ' + time;
  }
  updateClock();
  setInterval(updateClock, 30000);

  // Interactive HUD: collapse/expand provider cards
  document.querySelectorAll('.p-card .p-toggle').forEach(function (btn) {
    btn.addEventListener('click', function () {
      var card = btn.closest('.p-card');
      var collapsed = card.classList.toggle('is-collapsed');
      btn.setAttribute('aria-expanded', collapsed ? 'false' : 'true');
      var chev = btn.querySelector('.chev');
      if (chev) chev.textContent = collapsed ? '›' : '⌄';
    });
  });

  // Account menus. Demo data only: row = [label, % left, % of window left, reset]
  var accounts = {
    antigravity: [
      { name: 'alex@example.com', label: 'Google AI Pro · alex@example.com' },
      {
        name: 'alex.work@example.com', label: 'Google AI Ultra · alex.work@example.com',
        groups: [
          { pill: 'Neon', title: 'GEMINI 4 NEON', sub: 'Hydrogen · Flash', rows: [['5h', 92, 61, '3h 3m'], ['Weekly', 78, 52, '3d 15h']] },
          { pill: 'Claude', title: 'CLAUDE OPUS 5.5', sub: 'Sonnet 5.5 · GPT-OSS', rows: [['5h', 64, 33, '1h 39m'], ['Weekly', 57, 70, '4d 21h']] },
          { pill: 'Argon', title: 'GEMINI 4 ARGON', rows: [['Weekly', 100, null, 'Ready']] }
        ]
      }
    ],
    codex: [
      { name: 'Personal', label: 'Plus · alex@example.com' },
      {
        name: 'Acme Workspace', label: 'Business · alex@example.com', credits: true,
        groups: [{ pill: 'Codex', rows: [['5h', 88, 46, '2h 18m'], ['Weekly', 73, 64, '4d 11h']] }]
      }
    ]
  };

  function level(pct) { return pct >= 50 ? 'ok' : pct >= 20 ? 'warn' : 'crit'; }

  function rowHtml(row) {
    var pct = row[1], pace = row[2], lvl = level(pct);
    var tick = pace === null ? '' :
      '<div class="q-tick ' + (pace <= pct ? 'on-fill' : 'on-track') + '" style="--x:' + pace + '%"></div>';
    return '<div class="q-row"><span class="q-lbl">' + row[0] + '</span>' +
      '<div class="q-bar"><div class="q-fill ' + lvl + '" style="--w:' + pct + '%"></div>' + tick + '</div>' +
      '<span class="q-pct ' + lvl + '">' + pct + '%</span><span class="q-rst">' + row[3] + '</span></div>';
  }

  function bodyHtml(account) {
    var html = account.groups.map(function (g) {
      var head = g.title ? '<div class="g-head"><span>' + g.title + '</span> <span class="g-sub">' + (g.sub || '') + '</span></div>' : '';
      return '<div class="g-block">' + head + g.rows.map(rowHtml).join('') + '</div>';
    }).join('');
    if (account.credits) {
      html += '<div class="g-block"><div class="q-row"><span class="q-lbl">Credits</span>' +
        '<div class="q-bar"><div class="q-fill credits" style="--w:100%"></div></div>' +
        '<span class="q-pct credits">n/a</span><span class="q-rst">Available</span></div></div>';
    }
    return html;
  }

  function pillsHtml(account) {
    return account.groups.map(function (g) {
      var low = Math.min.apply(null, g.rows.map(function (r) { return r[1]; }));
      return '<span class="pill"><i class="dot ' + level(low) + '"></i>' + g.pill + ' <strong>' + low + '%</strong></span>';
    }).join('');
  }

  var acctMenu = document.getElementById('acctMenu');
  var acctButton = null; // the button whose menu is open

  function closeAcctMenu(refocus) {
    if (!acctButton) return;
    acctMenu.hidden = true;
    acctButton.setAttribute('aria-expanded', 'false');
    if (refocus) acctButton.focus();
    acctButton = null;
  }

  function switchAccount(btn, list, next) {
    var card = btn.closest('.p-card');
    var label = btn.querySelector('.p-acct-label');
    var dots = document.createElement('div');
    dots.className = 'switch-dots';
    dots.innerHTML = '<i></i><i></i><i></i>';
    label.textContent = 'Switching to ' + next.name + '…';
    btn.disabled = true;
    card.classList.add('is-switching');
    card.appendChild(dots);
    setTimeout(function () {
      card.querySelector('.p-body').innerHTML = next.body;
      card.querySelector('.p-pills').innerHTML = next.pills;
      list.forEach(function (a) { a.active = a === next; });
      label.textContent = next.label;
      btn.disabled = false;
      card.classList.remove('is-switching');
      dots.remove();
    }, 1300);
  }

  function openAcctMenu(btn, list) {
    closeAcctMenu();
    acctButton = btn;
    btn.setAttribute('aria-expanded', 'true');
    acctMenu.textContent = '';
    var title = document.createElement('div');
    title.className = 'acct-menu-title';
    title.textContent = btn.querySelector('.p-acct-label').textContent;
    acctMenu.appendChild(title);
    list.forEach(function (account) {
      var item = document.createElement('button');
      item.type = 'button';
      item.setAttribute('role', 'menuitemradio');
      item.setAttribute('aria-checked', account.active ? 'true' : 'false');
      item.textContent = account.name;
      item.addEventListener('click', function () {
        closeAcctMenu(true);
        if (!account.active) switchAccount(btn, list, account);
      });
      acctMenu.appendChild(item);
    });
    acctMenu.hidden = false;
    var slot = acctMenu.parentElement.getBoundingClientRect();
    var at = btn.getBoundingClientRect();
    acctMenu.style.left = (at.left - slot.left) + 'px';
    acctMenu.style.top = (at.bottom - slot.top + 4) + 'px';
    acctMenu.querySelector('[aria-checked="true"]').focus({ preventScroll: true });
  }

  document.querySelectorAll('.p-acct').forEach(function (btn) {
    var card = btn.closest('.p-card');
    var list = accounts[btn.dataset.accounts];
    list.forEach(function (account, i) {
      account.active = i === 0;
      // The first account is the one already in the page.
      account.body = i === 0 ? card.querySelector('.p-body').innerHTML : bodyHtml(account);
      account.pills = i === 0 ? card.querySelector('.p-pills').innerHTML : pillsHtml(account);
    });
    btn.addEventListener('click', function () {
      if (acctButton === btn) closeAcctMenu(); else openAcctMenu(btn, list);
    });
  });

  document.addEventListener('click', function (e) {
    if (acctButton && !acctMenu.contains(e.target) && !acctButton.contains(e.target)) closeAcctMenu();
  });
  if (acctMenu) {
    acctMenu.addEventListener('keydown', function (e) {
      if (e.key !== 'ArrowDown' && e.key !== 'ArrowUp') return;
      e.preventDefault();
      var items = Array.prototype.slice.call(acctMenu.querySelectorAll('button'));
      var step = e.key === 'ArrowDown' ? 1 : -1;
      items[(items.indexOf(document.activeElement) + step + items.length) % items.length].focus();
    });
  }

  // HUD summon / hide (⌥⇧A, Esc, or menubar robot button)
  var hud = document.getElementById('liveHud');
  var summonHint = document.getElementById('summonHint');
  var menubarToggle = document.getElementById('menubarToggle');

  function setHudVisible(visible) {
    if (!hud) return;
    closeAcctMenu();
    hud.classList.toggle('is-hidden', !visible);
    if (summonHint) summonHint.hidden = visible;
    if (menubarToggle) menubarToggle.classList.toggle('is-active', visible);
  }

  if (menubarToggle) {
    menubarToggle.addEventListener('click', function () {
      setHudVisible(hud.classList.contains('is-hidden'));
    });
  }
  if (summonHint) {
    summonHint.addEventListener('click', function () { setHudVisible(true); });
  }

  // Refresh micro-interaction
  var refreshBtn = document.getElementById('hudRefresh');
  var statusEl = document.getElementById('hudStatus');
  function triggerRefresh() {
    if (!refreshBtn || refreshBtn.classList.contains('spinning')) return;
    refreshBtn.classList.add('spinning');
    if (statusEl) statusEl.textContent = 'Refreshing…';
    setTimeout(function () {
      refreshBtn.classList.remove('spinning');
      if (statusEl) statusEl.textContent = 'Updated just now';
    }, 650);
  }
  if (refreshBtn) refreshBtn.addEventListener('click', triggerRefresh);

  // Settings icon inside HUD cycles themes
  var hudThemeCycle = document.getElementById('hudThemeCycle');
  if (hudThemeCycle) {
    hudThemeCycle.addEventListener('click', function () {
      var cur = root.dataset.theme || 'system';
      var next = themes[(themes.indexOf(cur) + 1) % themes.length];
      applyTheme(next);
    });
  }

  // Global keyboard shortcuts: ⌥⇧A toggles HUD, Esc hides, ⌘R refreshes
  window.addEventListener('keydown', function (e) {
    if (e.altKey && e.shiftKey && (e.code === 'KeyA' || e.key.toLowerCase() === 'a')) {
      e.preventDefault();
      setHudVisible(hud.classList.contains('is-hidden'));
    } else if (e.key === 'Escape' && acctButton) {
      closeAcctMenu(true);
    } else if (e.key === 'Escape' && hud && !hud.classList.contains('is-hidden')) {
      setHudVisible(false);
    } else if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'r' && hud && !hud.classList.contains('is-hidden')) {
      e.preventDefault();
      triggerRefresh();
    }
  });

  // Copy SQL button
  document.querySelectorAll('.copy-btn').forEach(function (btn) {
    btn.addEventListener('click', function () {
      var target = document.querySelector(btn.dataset.copy);
      if (!target) return;
      navigator.clipboard.writeText(target.textContent.trim()).then(function () {
        btn.textContent = 'Copied';
        setTimeout(function () { btn.textContent = 'Copy'; }, 1400);
      });
    });
  });

  // Recent updates collapsible card
  var updatesCard = document.getElementById('updatesCard');
  var updatesToggle = document.getElementById('updatesToggle');
  if (updatesCard && updatesToggle) {
    updatesToggle.addEventListener('click', function () {
      var expanded = updatesCard.classList.toggle('is-expanded');
      updatesToggle.setAttribute('aria-expanded', expanded ? 'true' : 'false');
      updatesToggle.setAttribute('aria-label', expanded ? 'Collapse updates' : 'Expand updates');
    });
  }
})();
