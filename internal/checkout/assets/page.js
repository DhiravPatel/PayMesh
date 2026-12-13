/* PayMesh hosted checkout enhancements (ES5, no dependencies). The pages work without this
   script; it adds status polling, the automatic continue/return and "try another method". */
(function () {
  'use strict';
  var root = document.getElementById('pm-root');
  if (!root) { return; }
  var d = root.dataset || {};
  var live = document.getElementById('pm-live');

  function announce(msg) { if (live) { live.textContent = msg; } }

  function store(key, value) {
    try { window.sessionStorage.setItem(key, value); } catch (e) { /* storage disabled */ }
  }
  function load(key) {
    try { return window.sessionStorage.getItem(key); } catch (e) { return null; }
  }
  function drop(key) {
    try { window.sessionStorage.removeItem(key); } catch (e) { /* storage disabled */ }
  }

  // The secret of the open page, for this tab only and only until there is a result. The page
  // cookie normally reopens the page; this covers a cookie that expired or was deleted while the
  // customer was in another app. The secret goes out in the URL once and the server redirects to
  // the clean URL, so it does not enter the history. It is dropped first and stored again only by
  // a page that loaded: there is no loop.
  var secretKey = d.sessionId ? 'pm_cs:' + d.sessionId : 'pm_pt:' + (d.paymentId || '');
  if (d.kind === 'lost') {
    var kept = load(secretKey);
    drop(secretKey);
    if (kept && d.reloadHref) {
      window.location.replace(d.reloadHref + (d.reloadHref.indexOf('?') < 0 ? '?' : '&') +
        (d.sessionId ? 'client_secret' : 'token') + '=' + encodeURIComponent(kept));
    }
    return;
  }
  if (d.done) {
    drop(secretKey);
  } else if (d.clientSecret) {
    store(secretKey, d.clientSecret);
  }

  // Move focus to the page heading after a server-side state change (screen readers announce it).
  var heading = document.querySelector('.pm-heading');
  if (heading && d.kind !== 'link' && load('pm_focus') === '1') {
    heading.focus();
  }
  store('pm_focus', '1');

  // "Try another payment method" after a failed redirect payment, in the tab that opened the
  // session (elsewhere its page could not be opened).
  var again = document.getElementById('pm-again');
  if (again && load('pm_cs:' + again.getAttribute('data-session-id'))) {
    again.setAttribute('href', again.getAttribute('data-href'));
    again.hidden = false;
  }

  // Continue to the provider automatically, once per next action (Back returns here without a loop).
  var cont = document.querySelector('[data-auto-continue]');
  if (cont) {
    var contKey = 'pm_cont:' + (d.paymentId || '') + ':' + (d.actionRef || '');
    if (!load(contKey)) {
      store(contKey, '1');
      announce('Continuing to your payment provider.');
      window.setTimeout(function () {
        if (cont.tagName === 'FORM') { cont.submit(); } else { window.location.assign(cont.getAttribute('href')); }
      }, 600);
    }
  }

  // Payment link landing: open the session automatically (bots that only GET never do).
  var linkForm = document.querySelector('form[data-auto-submit]');
  if (linkForm) {
    var submitted = false;
    linkForm.addEventListener('submit', function (ev) {
      if (submitted) { ev.preventDefault(); }
      submitted = true;
    });
    if (!load('pm_link:' + linkForm.getAttribute('action'))) {
      store('pm_link:' + linkForm.getAttribute('action'), '1');
      submitted = true;
      linkForm.submit();
    }
  }

  // Payment page: the running total. The server works out the real one.
  var form = document.getElementById('pm-page');
  var totalBox = document.getElementById('pm-total');
  if (form && totalBox) {
    var exponent = parseInt(form.getAttribute('data-exponent'), 10) || 0;
    var currency = form.getAttribute('data-currency');
    var showTotal = function () {
      var scale = Math.pow(10, exponent);
      var total = 0;
      var list = form.querySelectorAll('[data-pm-price],[data-pm-amount]');
      for (var i = 0; i < list.length; i++) {
        var el = list[i];
        if (el.hasAttribute('data-pm-amount')) {
          var typed = Number(el.value.replace(/,/g, ''));
          if (typed > 0) { total += Math.round(typed * scale); }
        } else if (el.type !== 'checkbox' || el.checked) {
          total += Math.max(parseInt(el.value, 10) || 0, 0) * Number(el.getAttribute('data-pm-price'));
        }
      }
      var money = function (minor) {
        try {
          return new Intl.NumberFormat(currency === 'INR' ? 'en-IN' : 'en', { style: 'currency', currency: currency,
            minimumFractionDigits: exponent, maximumFractionDigits: exponent }).format(minor / scale);
        } catch (e) {
          return currency + ' ' + (minor / scale).toFixed(exponent);
        }
      };
      // A code that was applied counts while it is still in the field; the server works it out again.
      var discount = document.getElementById('pm-discount');
      var codeInput = document.getElementById('pm-coupon');
      if (discount) {
        var off = 0;
        if (codeInput && codeInput.value.trim().toUpperCase() === discount.getAttribute('data-code')) {
          var percent = Number(discount.getAttribute('data-percent'));
          off = percent > 0 ? Math.floor((total * percent * 2 + 10000) / 20000) : Number(discount.getAttribute('data-amount'));
          off = Math.min(off, total);
        }
        discount.hidden = off <= 0;
        document.getElementById('pm-discount-amount').textContent = '\u2212' + money(off);
        total -= off;
      }
      document.getElementById('pm-total-amount').textContent = money(total);
      totalBox.hidden = false;
    };
    form.addEventListener('input', showTotal);
    form.addEventListener('change', showTotal);
    window.addEventListener('pageshow', showTotal);
    showTotal();
  }

  // Receipt.
  var print = document.getElementById('pm-print');
  if (print) {
    print.hidden = false;
    print.addEventListener('click', function () { window.print(); });
  }

  // Automatic return to the merchant after a result, with a visible countdown and a way to stay.
  var ret = document.getElementById('pm-return');
  if (ret) {
    var count = document.getElementById('pm-return-count');
    var left = parseInt(ret.getAttribute('data-delay'), 10) || 5;
    var timer = null;
    ret.hidden = false;
    timer = window.setInterval(function () {
      left -= 1;
      if (count) { count.textContent = String(Math.max(left, 0)); }
      if (left <= 0) {
        window.clearInterval(timer);
        window.location.assign(ret.getAttribute('data-target'));
      }
    }, 1000);
    var stay = document.getElementById('pm-stay');
    if (stay) {
      stay.addEventListener('click', function () {
        window.clearInterval(timer);
        ret.textContent = 'Automatic return cancelled.';
        announce('Automatic return cancelled.');
      });
    }
  }

  // Status polling: reload the page when the session or payment state changes.
  if (!d.poll || !d.pollSrc || !window.XMLHttpRequest) { return; }
  var started = Date.now();
  var pending = false;
  var stopped = false;
  var pollTimer = null;
  var reloads = parseInt(load('pm_reloads') || '0', 10);

  function delay() {
    if (d.poll === 'slow') { return 15000; }
    var age = Date.now() - started;
    if (age < 120000) { return age < 30000 ? 3000 : 5000; }
    return 15000;
  }

  function changed(body) {
    var p = body;
    if (body.object === 'checkout_session_public') {
      if (body.status !== d.sessionStatus) { return true; }
      p = body.payment || null;
    }
    var id = p && p.id ? p.id : '';
    var status = p && p.status ? p.status : '';
    var ref = p && p.next_action && p.next_action.type ? p.next_action.type : '';
    return id !== (d.paymentId || '') || status !== (d.paymentStatus || '') || ref !== (d.actionRef || '');
  }

  function schedule() {
    window.clearTimeout(pollTimer);
    if (!stopped) { pollTimer = window.setTimeout(poll, delay()); }
  }

  function poll() {
    if (pending || stopped || document.hidden) { return; }
    pending = true;
    var xhr = new XMLHttpRequest();
    xhr.open('GET', d.pollSrc, true);
    xhr.setRequestHeader('Accept', 'application/json');
    if (d.clientSecret) { xhr.setRequestHeader('PayMesh-Client-Secret', d.clientSecret); }
    xhr.onreadystatechange = function () {
      if (xhr.readyState !== 4) { return; }
      pending = false;
      if (xhr.status === 200) {
        var body = null;
        try { body = JSON.parse(xhr.responseText); } catch (e) { body = null; }
        if (body && changed(body)) {
          // Guard against a reload loop if the page and the API disagree.
          if (reloads < 20) {
            store('pm_reloads', String(reloads + 1));
            stopped = true;
            announce('Payment status updated. Loading.');
            window.location.replace(d.reloadHref);
            return;
          }
        } else {
          store('pm_reloads', '0');
        }
      } else if (xhr.status === 401 || xhr.status === 404) {
        stopped = true;
        return;
      }
      schedule();
    };
    xhr.send();
  }

  document.addEventListener('visibilitychange', function () {
    if (!document.hidden && !pending && !stopped) {
      window.clearTimeout(pollTimer);
      poll();
    }
  });
  schedule();
})();
