<template>
  <div class="md3-body-medium">
    <p>抓取订阅时，服务读取来源通过 subscription-userinfo 上报的累计上传和下载字节数。首次有效读数用于建立基线。</p>
    <p class="mt-2">后续增量记在抓取当天，可能包含手机直连或同一账号在其他设备上的用量。未上报用量的来源不会产生记录。此统计与 NAS 的 mihomo 计数器无关。</p>
    <p class="mt-2">历史用量按来源当前优先级分组。来源删除后仍保留日账，单列为已删除或未知。</p>
  </div>
</template>
