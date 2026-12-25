sh todo.sh add milk
sh todo.sh add "two eggs"
test "$(sh todo.sh list)" = "1. milk
2. two eggs"
