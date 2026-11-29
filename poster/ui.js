(function () {
  var token = document.querySelector('meta[name="poster-token"]').content;
  var forms = [document.getElementById('form-blog'), document.getElementById('form-share')];
  var tabs = [document.getElementById('tab-blog'), document.getElementById('tab-share')];
  var shareCount = document.getElementById('share-count');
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

  forms.forEach(function (form) {
    var picked = [];
    var fresh = form.querySelector('.tag-new');

    function renderTags() {
      form.elements.tags.value = picked.join(',');
      drawPreview();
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
  var previewHtml = '';
  var frameReady = false;
  var scene = '';
  var blobs = [];

  frame.addEventListener('load', function () {
    frameReady = true;
    scene = '';
    drawPreview();
  });
  frame.srcdoc = '<!doctype html><html><head><meta charset="utf-8"><link rel="stylesheet" href="/site/assets/css/effects.css"><link rel="stylesheet" href="/site/assets/css/site.css"><script src="/site/assets/js/media.js"><\/script></head><body class="preview-doc"><div id="pv"></div></body></html>';

  function activeForm() {
    return forms.filter(function (f) {
      return !f.hidden;
    })[0];
  }

  function activeFiles(form) {
    var field = form.elements.media || form.elements.image;
    return Array.from(field.files);
  }

  function kindOf(file) {
    if (/^video\//.test(file.type) || /\.(mp4|m4v|mov|webm|mkv)$/i.test(file.name)) return 'video';
    return /\.gif$/i.test(file.name) ? 'animated' : 'image';
  }

  function drawPreview() {
    if (!frameReady) return;
    var doc = frame.contentDocument;
    var rq = frame.contentWindow.rqMedia;
    var form = activeForm();
    var files = activeFiles(form);
    var key = forms.indexOf(form) + ':' + files.map(function (f) {
      return f.name + f.size + f.lastModified;
    }).join('|');

    function make(tag, className, text) {
      var n = doc.createElement(tag);
      if (className) n.className = className;
      if (text) n.textContent = text;
      return n;
    }

    function mediaNode(url, kind) {
      var n = kind === 'video' ? make('video') : make('img');
      n.src = url;
      if (kind === 'video') {
        n.muted = true;
        n.preload = 'metadata';
      } else {
        n.alt = '';
      }
      return n;
    }

    if (key !== scene) {
      scene = key;
      blobs.forEach(URL.revokeObjectURL);
      blobs = files.map(function (f) {
        return URL.createObjectURL(f);
      });
      var root = doc.getElementById('pv');
      var body;
      if (form === forms[0]) {
        body = make('div', 'post-body');
        body.id = 'pv-body';
        var heading = make('div', 'post-heading');
        heading.id = 'pv-head';
        var quote = make('blockquote', 'post-quote');
        quote.id = 'pv-quote';
        if (files.length) root.replaceChildren(mediaNode(blobs[0], 'image'), heading, quote, body);
        else root.replaceChildren(heading, quote, body);
      } else {
        var strip = make('aside', 'memo-strip memo-hue-0' + (files.length ? ' gallery-strip' : ''));
        var head = make('header', 'memo-head');
        head.append(make('span', 'memo-id', '◈ ' + (files.length ? 'GALLERY' : 'MEMO') + '.NEW'));
        body = make('div', 'memo-body');
        body.id = 'pv-body';
        strip.append(head, body);
        if (files.length) {
          var kinds = files.map(kindOf);
          var n = files.length;
          if (n === 1 && kinds[0] === 'video') {
            strip.append(rq.player({ src: blobs[0], audio: true }, ''));
          } else {
            var grid = make('div', 'feed-media feed-media-' + (n === 1 ? 1 : n === 2 || n === 4 ? 2 : 3));
            files.forEach(function (f, i) {
              var tile = make('div', 'feed-tile');
              tile.append(mediaNode(blobs[i], kinds[i]));
              if (kinds[i] !== 'image') tile.append(make('span', 'tile-badge tile-kind', kinds[i] === 'video' ? '▶' : 'GIF'));
              grid.append(tile);
            });
            strip.append(grid);
          }
          var tiles = make('div', 'gallery-grid preview-tile');
          var tile = make('div', 'gallery-tile');
          tile.append(mediaNode(blobs[0], kinds[0]));
          if (kinds[0] !== 'image') tile.append(make('span', 'tile-badge tile-kind', kinds[0] === 'video' ? '▶' : 'GIF'));
          if (n > 1) tile.append(make('span', 'tile-badge tile-count', '▣ ' + n));
          tiles.append(tile);
          root.replaceChildren(strip, tiles);
          return fill(doc);
        }
        root.replaceChildren(strip);
      }
    }
    fill(doc);
  }

  function fill(doc) {
    var form = activeForm();
    var head = doc.getElementById('pv-head');
    if (head) {
      var title = doc.createElement('h1');
      title.className = 'post-title';
      title.textContent = form.elements.title.value.trim() || 'untitled';
      head.replaceChildren(title);
      var tags = form.elements.tags.value.split(',').filter(Boolean).map(function (tag) {
        return '#' + tag.toLowerCase().replace(/\s+/g, '-');
      }).join(' ');
      if (tags) {
        var chips = doc.createElement('span');
        chips.className = 'entry-tag post-tags';
        chips.textContent = tags;
        head.append(chips);
      }
      var quote = doc.getElementById('pv-quote');
      quote.textContent = form.elements.quote.value.trim();
      quote.hidden = !quote.textContent;
    }
    var body = doc.getElementById('pv-body');
    body.innerHTML = previewHtml;
    body.hidden = !previewHtml;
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
        previewHtml = out.html;
        drawPreview();
      })
      .catch(function (err) {
        if (seq !== previewSeq) return;
        previewHtml = '<p>preview lost: ' + err.message.replace(/[&<>]/g, '') + '</p>';
        drawPreview();
      });
  }

  function renderPreview() {
    var form = activeForm();
    clearTimeout(previewTimer);
    previewTimer = setTimeout(fetchPreview, 250, form.elements.body.value);
    shareCount.textContent = [...forms[1].elements.body.value.trim()].length + ' / 1000';
    drawPreview();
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
      statusLine.textContent = form.elements.media && form.elements.media.files.length ? 'converting media, this can take several minutes...' : 'writing...';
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
          var merge = form.elements.merge.checked;
          var push = form.elements.push.checked;
          form.reset();
          form.elements.commit.checked = commit;
          form.elements.merge.checked = merge;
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
