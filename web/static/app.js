// WA Router admin: copy buttons, confirmations, the statistics filters and
// the link generator. The pages work without this script except for copying
// and the generator.
(function () {
  'use strict';

  // Copy buttons: <button data-copy="text">.
  document.addEventListener('click', function (e) {
    var button = e.target.closest('[data-copy]');
    if (!button) return;
    var text = button.getAttribute('data-copy');
    var done = function () {
      if (button.dataset.label === undefined) button.dataset.label = button.textContent;
      button.textContent = '已复制';
      clearTimeout(button.copyTimer);
      button.copyTimer = setTimeout(function () { button.textContent = button.dataset.label; }, 1500);
    };
    var fallback = function () {
      var area = document.createElement('textarea');
      area.value = text;
      area.setAttribute('readonly', '');
      area.style.position = 'fixed';
      area.style.opacity = '0';
      document.body.appendChild(area);
      area.select();
      try { if (document.execCommand('copy')) done(); } catch (err) { /* nothing else to try */ }
      document.body.removeChild(area);
    };
    if (navigator.clipboard && window.isSecureContext) {
      navigator.clipboard.writeText(text).then(done, fallback);
    } else {
      fallback();
    }
  });

  // Show or hide a password field: <button data-reveal="field-id">.
  document.addEventListener('click', function (e) {
    var button = e.target.closest('[data-reveal]');
    if (!button) return;
    var field = document.getElementById(button.getAttribute('data-reveal'));
    var show = field.type === 'password';
    field.type = show ? 'text' : 'password';
    button.textContent = show ? '隐藏' : '显示';
  });

  // Confirmations: <form data-confirm="question">. A form with data-slug
  // asks before a site's link path changes, which breaks published links.
  document.addEventListener('submit', function (e) {
    var form = e.target;
    var question = form.getAttribute('data-confirm');
    var slug = form.getAttribute('data-slug');
    if (slug) {
      var field = form.querySelector('[name=slug]');
      if (field && field.value.trim().toLowerCase().replace(/^\/+/, '') !== slug) {
        question = '修改链接路径后，所有已发布的 /' + slug + ' 链接都会失效。确定修改吗？';
      }
    }
    if (question && !window.confirm(question)) e.preventDefault();
  });

  // Statistics filters apply as soon as they change; a custom range waits
  // for its Apply button.
  var filters = document.querySelector('form.filters');
  if (filters) {
    var period = filters.querySelector('[name=p]');
    var range = filters.querySelector('.custom-range');
    filters.addEventListener('change', function (e) {
      if (e.target === period) {
        range.hidden = period.value !== 'custom';
        if (period.value === 'custom') return;
      }
      if (e.target.name === 'site') filters.querySelector('[name=number]').value = '';
      if (e.target.type === 'date') return;
      filters.submit();
    });
  }

  // Link generator on the site page. It encodes the message the way the
  // server decodes it: encodeURIComponent, so a space is %20, a line break
  // %0A, and # ? % / are escaped.
  var gen = document.querySelector('.generator');
  if (gen) {
    var base = gen.getAttribute('data-base');
    var preset = gen.getAttribute('data-preset');
    var message = gen.querySelector('#gen-msg');
    var tag = gen.querySelector('#gen-tag');
    var out = function (name) { return gen.querySelector('[data-out="' + name + '"]'); };
    var update = function () {
      var text = message.value.replace(/\r\n?/g, '\n').replace(/[\u0000-\u0009\u000B-\u001F\u007F]/g, '').trim();
      text = Array.from(text).slice(0, 1000).join('');
      var src = tag.value.replace(/[^A-Za-z0-9_.\-]/g, '').slice(0, 32).toLowerCase();
      var link = base + (text ? '/' + encodeURIComponent(text) : '') + (src ? '?src=' + src : '');
      out('count').textContent = Array.from(text).length.toLocaleString('en-US');
      out('length').textContent = link.length.toLocaleString('en-US');
      out('link').textContent = link;
      out('warn').hidden = link.length <= 2000;
      out('copy').setAttribute('data-copy', link);
      out('preview').textContent = text || preset;
      out('preview-label').textContent = text ? '访客会在 WhatsApp 聊天框里看到'
        : preset ? '链接里没有消息，将使用网站的预设消息' : '链接里没有消息，网站也没有预设消息，聊天框会是空的';
    };
    message.addEventListener('input', update);
    tag.addEventListener('input', update);
    update();
  }
})();
