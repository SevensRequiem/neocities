(function () {
  var token = document.querySelector('meta[name="poster-token"]').content;
  var forms = [document.getElementById('form-blog'), document.getElementById('form-share')];
  var tabs = [document.getElementById('tab-blog'), document.getElementById('tab-share')];
  var memoCount = document.getElementById('memo-count');
  var next = document.querySelector('meta[name="poster-next"]').content.split(' ').map(Number);
  var frame = document.getElementById('preview-frame');
  var statusLine = document.getElementById('status-line');

  var commonTags = JSON.parse(document.querySelector('meta[name="poster-tags"]').content);

  function tagChip(label, onClick) {
    var chip = document.createElement('button');
    chip.type = 'button';
    chip.className = 'tag-chip';
    chip.textContent = label;
    chip.addEventListener('click', onClick);
    return chip;
  }

  forms.slice(0, 2).forEach(function (form) {
    var picked = [];
    var fresh = form.querySelector('.tag-new');

    function renderTags() {
      form.elements.tags.value = picked.join(',');
      form.querySelector('.tag-picked').replaceChildren.apply(
        form.querySelector('.tag-picked'),
        picked.map(function (tag) {
          return tagChip('- ' + tag, function () {
            picked.splice(picked.indexOf(tag), 1);
            renderTags();
          });
        })
      );
      form.querySelector('.tag-common').replaceChildren.apply(
        form.querySelector('.tag-common'),
        commonTags
          .filter(function (tag) {
            return picked.indexOf(tag) < 0;
          })
          .map(function (tag) {
            return tagChip('+ ' + tag, function () {
              picked.push(tag);
              renderTags();
            });
          })
      );
    }

    function addFresh() {
      var tag = fresh.value.replace(/,/g, ' ').trim();
      fresh.value = '';
      if (tag && picked.indexOf(tag) < 0) picked.push(tag);
      renderTags();
    }

    form.querySelector('.tag-add').addEventListener('click', addFresh);
    fresh.addEventListener('keydown', function (e) {
      if (e.key !== 'Enter') return;
      e.preventDefault();
      addFresh();
    });
    form.addEventListener('reset', function () {
      picked = [];
      renderTags();
    });
    renderTags();
  });

  var previewTimer = 0;
  var previewSeq = 0;
  var previewURLs = [];
  var lastOut = { html: '', words: 0, videos: [] };

  frame.srcdoc = '<!doctype html><html lang="en"><head><meta charset="utf-8" /><link rel="stylesheet" href="/site/assets/css/site.css" /></head><body><div id="root"></div></body></html>';
  frame.addEventListener('load', function () {
    var root = frame.contentDocument.getElementById('root');
    root.style.display = 'flex';
    root.style.flexDirection = 'column';
    root.style.gap = '18px';
    root.style.padding = '18px';
    paint();
  });

  function el(tag, className, text) {
    var node = frame.contentDocument.createElement(tag);
    node.className = className;
    node.textContent = text || '';
    return node;
  }

  function picture(file, className) {
    var img = el('img', className);
    var url = URL.createObjectURL(file);
    previewURLs.push(url);
    img.src = url;
    img.alt = '';
    return img;
  }

  function stamp() {
    return new Date().toISOString().slice(0, 10).replace(/-/g, '.');
  }

  function tagLine(form) {
    return form.elements.tags.value.split(',').filter(Boolean).map(function (tag) {
      return '#' + tag.toLowerCase().replace(/\s+/g, '-');
    }).join(' ');
  }

  function blogCard(form, out) {
    var card = el('article', 'entry-card post-card');
    var head = el('header', 'entry-head');
    head.append(el('span', 'panel-title', '::ENTRY.' + String(next[0]).padStart(3, '0')), el('span', 'entry-tag', stamp() + ' :: ' + out.words + ' words'));
    card.append(head);
    var file = form.elements.image.files[0];
    if (file) {
      var shot = el('div', 'mosaic-frame post-frame');
      shot.append(picture(file, 'mosaic-img'));
      card.append(shot);
    }
    var heading = el('div', 'post-heading');
    heading.append(el('h1', 'post-title', form.elements.title.value.trim() || 'untitled'));
    if (tagLine(form)) heading.append(el('span', 'entry-tag post-tags', tagLine(form)));
    card.append(heading);
    if (form.elements.quote.value.trim()) card.append(el('blockquote', 'post-quote', form.elements.quote.value.trim()));
    var body = el('div', 'post-body');
    body.innerHTML = out.html;
    card.append(body);
    return [card];
  }

  function shareCards(form, out) {
    var files = Array.from(form.elements.images.files).slice(0, 8);
    var text = form.elements.body.value.trim();
    var cards = [];
    if (form.elements.memo.checked && (text || files.length)) {
      var strip = el('aside', 'memo-strip memo-hue-' + ((next[1] - 1) % 7));
      var head = el('header', 'memo-head');
      head.append(el('span', 'memo-id', '◈ MEMO.' + String(next[1]).padStart(3, '0')), el('span', 'memo-stamp', new Date().toISOString().slice(0, 16).replace(/-/g, '.').replace('T', ' ')));
      strip.append(head);
      if (text) {
        var body = el('div', 'memo-body');
        body.innerHTML = out.html;
        strip.append(body);
      }
      if (files.length) {
        var grid = el('div', 'memo-images memo-images-' + Math.min(files.length, 3));
        files.forEach(function (f) {
          var tile = el('span', 'memo-image');
          tile.append(picture(f, ''));
          grid.append(tile);
        });
        strip.append(grid);
      }
      out.videos.forEach(function (v) {
        var box = el('div', 'memo-video');
        var play = el('span', 'video-play');
        var thumb = el('img', 'memo-video-thumb');
        thumb.src = 'https://i.ytimg.com/vi/' + v.id + '/hqdefault.jpg';
        thumb.alt = '';
        play.append(thumb, el('span', 'video-glyph', '►'), el('span', 'memo-video-tag', 'youtube'));
        box.append(play);
        strip.append(box);
      });
      cards.push(strip);
    }
    if (files.length) {
      var holder = el('div', 'body');
      holder.innerHTML = out.html;
      var caption = holder.textContent.replace(/\s+/g, ' ').trim();
      var gallery = el('article', 'entry-card gallery-card');
      var label = el('header', 'entry-head');
      label.style.padding = '12px 14px 0';
      label.append(el('span', 'panel-title', '::GALLERY'), el('span', 'entry-tag', files.length + ' new frame' + (files.length > 1 ? 's' : '') + (tagLine(form) ? ' :: ' + tagLine(form) : '')));
      var tiles = el('div', 'gallery-grid');
      tiles.style.paddingTop = '10px';
      files.forEach(function (f) {
        var tile = el('span', 'gallery-tile');
        var meta = el('span', 'gallery-meta');
        meta.append(el('span', 'gallery-meta-cap', caption), el('span', 'gallery-meta-stamp', stamp()));
        tile.append(picture(f, ''), meta);
        tiles.append(tile);
      });
      gallery.append(label, tiles);
      cards.push(gallery);
    }
    if (!cards.length) cards.push(el('p', 'entry-tag', form.elements.memo.checked ? 'write something or attach an image.' : 'a gallery-only post needs an image.'));
    return cards;
  }

  function paint() {
    var doc = frame.contentDocument;
    var root = doc && doc.getElementById('root');
    if (!root) return;
    previewURLs.forEach(URL.revokeObjectURL);
    previewURLs = [];
    var form = forms[0].hidden ? forms[1] : forms[0];
    root.replaceChildren.apply(root, form === forms[0] ? blogCard(form, lastOut) : shareCards(form, lastOut));
  }

  function fetchPreview(text) {
    var seq = ++previewSeq;
    fetch('/preview', {
      method: 'POST',
      headers: { 'X-Poster-Token': token, 'Content-Type': 'application/json' },
      body: JSON.stringify({ body: text })
    })
      .then(function (res) {
        return res.json();
      })
      .then(function (out) {
        if (seq !== previewSeq) return;
        if (out.error) throw new Error(out.error);
        lastOut = { html: out.html, words: out.words, videos: out.videos || [] };
        paint();
      })
      .catch(function (err) {
        if (seq !== previewSeq) return;
        lastOut = { html: '', words: 0, videos: [] };
        paint();
        var root = frame.contentDocument && frame.contentDocument.getElementById('root');
        if (root) root.prepend(el('p', 'entry-tag', 'preview lost: ' + err.message));
      });
  }

  function renderPreview() {
    var form = forms[0].hidden ? forms[1] : forms[0];
    clearTimeout(previewTimer);
    previewTimer = setTimeout(fetchPreview, 250, form.elements.body.value);
    memoCount.textContent = [...forms[1].elements.body.value.trim()].length + ' / 1000';
    paint();
  }

  var workspace = document.querySelector('.workspace');
  var qaTab = document.getElementById('tab-qa');
  var qaInbox = document.getElementById('qa-inbox');
  var qaItems = document.getElementById('qa-items');

  tabs.forEach(function (tab, i) {
    tab.addEventListener('click', function () {
      tabs.forEach(function (t, j) {
        t.setAttribute('aria-selected', i === j);
        forms[j].hidden = i !== j;
      });
      qaTab.setAttribute('aria-selected', false);
      qaInbox.hidden = true;
      workspace.hidden = false;
      renderPreview();
    });
  });

  function qaRequest(method, path, body) {
    return fetch(path, {
      method: method,
      headers: { 'X-Poster-Token': token },
      body: body && JSON.stringify(body)
    })
      .then(function (res) {
        return res.json();
      })
      .then(function (out) {
        if (out.error) throw new Error(out.error);
        return out;
      });
  }

  function qaFail(err) {
    statusLine.className = 'status-line status-error';
    statusLine.textContent = 'signal lost: ' + err.message;
  }

  function qaItem(item) {
    var form = document.createElement('form');
    form.className = 'post-form qa-item' + (item.answered ? '' : ' qa-pending');
    var question = document.createElement('p');
    question.className = 'qa-question';
    question.textContent = item.question;
    var meta = document.createElement('span');
    meta.className = 'field-label';
    meta.textContent = 'asked ' + item.asked.slice(0, 16).replace('T', ' ') + (item.answered ? ' :: answered ' + item.answered.slice(0, 16).replace('T', ' ') : ' :: pending');
    var answer = document.createElement('textarea');
    answer.className = 'field-input qa-answer';
    answer.maxLength = 4000;
    answer.required = true;
    answer.value = item.answer || '';
    answer.setAttribute('aria-label', 'answer');
    var save = document.createElement('button');
    save.className = 'submit-btn';
    save.textContent = item.answered ? 'update' : 'answer';
    var remove = document.createElement('button');
    remove.type = 'button';
    remove.className = 'tag-chip';
    remove.textContent = 'delete';
    var row = document.createElement('div');
    row.className = 'tag-row';
    row.append(save, remove);
    form.append(question, meta, answer, row);

    form.addEventListener('submit', function (e) {
      e.preventDefault();
      save.disabled = true;
      qaRequest('PUT', '/qa/' + item.id, { answer: answer.value })
        .then(function (out) {
          statusLine.className = 'status-line';
          statusLine.textContent = out.done;
          loadInbox();
        })
        .catch(qaFail)
        .finally(function () {
          save.disabled = false;
        });
    });
    remove.addEventListener('click', function () {
      if (remove.textContent === 'delete') {
        remove.textContent = 'really delete';
        return;
      }
      qaRequest('DELETE', '/qa/' + item.id)
        .then(function (out) {
          statusLine.className = 'status-line';
          statusLine.textContent = out.done;
          form.remove();
        })
        .catch(qaFail);
    });
    return form;
  }

  function loadInbox() {
    qaRequest('GET', '/qa/inbox')
      .then(function (items) {
        qaItems.replaceChildren.apply(qaItems, items.map(qaItem));
        if (!items.length) qaItems.textContent = 'no questions yet.';
      })
      .catch(qaFail);
  }

  qaTab.addEventListener('click', function () {
    tabs.forEach(function (t) {
      t.setAttribute('aria-selected', false);
    });
    qaTab.setAttribute('aria-selected', true);
    workspace.hidden = true;
    qaInbox.hidden = false;
    loadInbox();
  });
  document.getElementById('qa-refresh').addEventListener('click', loadInbox);

  forms.forEach(function (form) {
    form.addEventListener('input', renderPreview);
    form.addEventListener('submit', function (e) {
      e.preventDefault();
      var button = form.querySelector('.submit-btn');
      button.disabled = true;
      statusLine.className = 'status-line';
      statusLine.textContent = 'writing...';
      fetch(form.getAttribute('action'), {
        method: 'POST',
        headers: { 'X-Poster-Token': token },
        body: new FormData(form)
      })
        .then(function (res) {
          return res.json();
        })
        .then(function (out) {
          if (out.error) throw new Error(out.error);
          statusLine.textContent = out.done;
          var commit = form.elements.commit.checked;
          var push = form.elements.push.checked;
          form.reset();
          form.elements.commit.checked = commit;
          form.elements.push.checked = push;
          renderPreview();
        })
        .catch(function (err) {
          statusLine.className = 'status-line status-error';
          statusLine.textContent = 'signal lost: ' + err.message;
        })
        .finally(function () {
          button.disabled = false;
        });
    });
  });
})();
