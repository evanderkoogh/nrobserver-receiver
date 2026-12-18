<?php
// A small PHP service to try the New Relic agent against nrobserver. It has NO New Relic calls: the service name comes
// from the auto_prepend_file hook (hooks/nr_service_prepend.php), the way an existing application would be adapted.
//
//   /work        a database query, a call to /downstream, and a log line
//   /downstream  a short sleep (it is the second service of a two-hop trace)
//   /boom        throws, to see an error span
$path = parse_url($_SERVER['REQUEST_URI'], PHP_URL_PATH);
switch ($path) {
case '/work':
    error_log("handling /work");
    $db = new PDO('sqlite::memory:');
    $db->exec('create table t (id integer, name text)');
    $st = $db->prepare('select * from t where id = ?');
    $st->execute([1]);
    $st->fetchAll();
    $ch = curl_init('http://127.0.0.1:5003/downstream');
    curl_setopt($ch, CURLOPT_RETURNTRANSFER, true);
    curl_exec($ch);
    curl_close($ch);
    usleep(20000);
    echo "ok\n";
    break;
case '/downstream':
    usleep(10000);
    echo "down\n";
    break;
case '/boom':
    throw new RuntimeException("boom");
default:
    http_response_code(404);
}
