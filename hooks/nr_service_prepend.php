<?php
// Names the service for every request. Runs before the app through php.ini `auto_prepend_file`; the app has no New
// Relic calls. The name is the agent's own entity name (newrelic.appname), from its linking metadata, which is an
// empty array until the agent has connected: then nothing is set for that request.
if (function_exists('newrelic_get_linking_metadata') && function_exists('newrelic_add_custom_parameter')) {
    $md = newrelic_get_linking_metadata();
    if (!empty($md['entity.name'])) {
        newrelic_add_custom_parameter('service', $md['entity.name']);
    }
}
