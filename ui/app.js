(function () {
  'use strict';

  var APP_ID = 'com.example.app';
  var output = document.getElementById('output');

  // Host Bridge：所有消息使用顶层字段（type/v/appId + 消息专有字段）。
  function send(type, fields) {
    if (!window.parent || window.parent === window) {
      return;
    }
    var msg = { type: type, v: 1, appId: APP_ID };
    if (fields) {
      Object.keys(fields).forEach(function (key) {
        msg[key] = fields[key];
      });
    }
    window.parent.postMessage(msg, '*');
  }

  function show(value) {
    if (output) {
      output.textContent = typeof value === 'string' ? value : JSON.stringify(value, null, 2);
    }
  }

  window.addEventListener('message', function (event) {
    var data = event.data;
    if (!data || data.v !== 1) {
      return;
    }
    if (data.type === 'ffos:context') {
      var user = data.user || {};
      show('用户: ' + (user.name || '') + '（角色: ' + (user.role || '') + '）');
    }
  });

  document.getElementById('btn-title').addEventListener('click', function () {
    send('ffos:window.setTitle', { title: 'My App' });
  });
  document.getElementById('btn-notify').addEventListener('click', function () {
    send('ffos:notify', { text: '来自独立应用示例的通知' });
  });

  send('ffos:context', {});
  fetch('api/hello', { credentials: 'same-origin' })
    .then(function (resp) { return resp.json(); })
    .then(function (data) { show(data); })
    .catch(function (err) { show('API 请求失败: ' + err); });
})();
